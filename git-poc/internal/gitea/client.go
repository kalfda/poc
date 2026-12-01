// Package gitea implements a minimal REST client for Gitea/Forgejo,
// covering just what the git-poc operator needs: organizations,
// repositories, deploy keys and access tokens.
package gitea

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Credentials holds either basic-auth credentials or a pre-generated
// token for the admin user.
type Credentials struct {
	Username string
	Password string // used for basic auth if Token is empty
	Token    string // used as "Authorization: token <token>" if set
}

// Client is a minimal Gitea/Forgejo API client.
type Client struct {
	baseURL string
	creds   Credentials
	http    *http.Client
}

func New(baseURL string, creds Credentials) *Client {
	return &Client{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		creds:   creds,
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.creds.Token != "" {
		req.Header.Set("Authorization", "token "+c.creds.Token)
	} else {
		req.SetBasicAuth(c.creds.Username, c.creds.Password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return &APIError{Method: method, Path: path, StatusCode: resp.StatusCode, Body: string(data)}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// APIError is returned for non-2xx API responses.
type APIError struct {
	Method     string
	Path       string
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("gitea api %s %s: %d: %s", e.Method, e.Path, e.StatusCode, e.Body)
}

// IsNotFound reports whether the error is a 404 from the API.
func IsNotFound(err error) bool {
	ae, ok := err.(*APIError)
	return ok && ae.StatusCode == http.StatusNotFound
}

// AdminUser returns the username the client authenticates as.
func (c *Client) AdminUser() string {
	return c.creds.Username
}

type Version struct {
	Version string `json:"version"`
}

func (c *Client) GetVersion(ctx context.Context) (string, error) {
	var v Version
	if err := c.do(ctx, http.MethodGet, "/api/v1/version", nil, &v); err != nil {
		return "", err
	}
	return v.Version, nil
}

// EnsureOrganization creates the organization if it does not exist yet.
func (c *Client) EnsureOrganization(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodGet, "/api/v1/orgs/"+url.PathEscape(name), nil, nil)
	if err == nil || !IsNotFound(err) {
		return err
	}
	return c.do(ctx, http.MethodPost, "/api/v1/orgs", map[string]any{
		"username": name,
	}, nil)
}

type Repository struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Private     bool   `json:"private"`
	CloneURL    string `json:"clone_url"`
	SSHURL      string `json:"ssh_url"`
	HTMLURL     string `json:"html_url"`
}

// GetRepository fetches owner/name, returning a nil repo and no error on 404.
func (c *Client) GetRepository(ctx context.Context, owner, name string) (*Repository, error) {
	var repo Repository
	err := c.do(ctx, http.MethodGet, "/api/v1/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil, &repo)
	if IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &repo, nil
}

// CreateOrganizationRepository creates a repository under an organization.
func (c *Client) CreateOrganizationRepository(ctx context.Context, owner string, repo Repository) (*Repository, error) {
	var out Repository
	err := c.do(ctx, http.MethodPost, "/api/v1/orgs/"+url.PathEscape(owner)+"/repos", map[string]any{
		"name":           repo.Name,
		"description":    repo.Description,
		"private":        repo.Private,
		"auto_init":      true, // give the repo an initial commit
		"default_branch": "main",
	}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteRepository(ctx context.Context, owner, name string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil, nil)
}

// AddDeployKey registers a (read-only) deploy key on a repository.
// Adding an already-existing key yields 422, which we treat as success.
func (c *Client) AddDeployKey(ctx context.Context, owner, name, title, publicKey string) error {
	err := c.do(ctx, http.MethodPost, "/api/v1/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name)+"/keys", map[string]any{
		"title":     title,
		"key":       publicKey,
		"read_only": true,
	}, nil)
	if err != nil {
		if ae, ok := err.(*APIError); ok && ae.StatusCode == http.StatusUnprocessableEntity {
			return nil
		}
		return err
	}
	return nil
}

type AccessToken struct {
	Name   string `json:"name"`
	SHA1   string `json:"sha1"`
	Scopes []string
}

// CreateRepositoryToken creates a read token for user (admin credentials
// required). It first tries a repository-scoped token
// ("read:repository#<repoID>", supported by Forgejo and newer Gitea),
// falling back to a plain read:repository scope. Returns the token value.
func (c *Client) CreateRepositoryToken(ctx context.Context, user, name string, repoID int64) (string, error) {
	var out AccessToken
	for _, scope := range []string{
		fmt.Sprintf("read:repository#%d", repoID),
		"read:repository",
	} {
		out = AccessToken{}
		err := c.do(ctx, http.MethodPost, "/api/v1/users/"+url.PathEscape(user)+"/tokens", map[string]any{
			"name":   name,
			"scopes": []string{scope},
		}, &out)
		if err == nil {
			return out.SHA1, nil
		}
		if ae, ok := err.(*APIError); !ok || ae.StatusCode != http.StatusBadRequest {
			return "", err
		}
	}
	return "", fmt.Errorf("unable to create token %q for user %q", name, user)
}

// DeleteToken removes a token by name (errors are ignored: token may not exist).
func (c *Client) DeleteToken(ctx context.Context, user, name string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/users/"+url.PathEscape(user)+"/tokens/"+url.PathEscape(name), nil, nil)
}
