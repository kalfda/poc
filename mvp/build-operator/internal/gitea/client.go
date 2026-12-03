// Package gitea is a minimal read-only Gitea API client for the
// BuildSource controller: resolve a branch HEAD and fetch a file at a
// ref, authenticated with the repository-scoped credentials the git
// plane copies into the user's namespace.
package gitea

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client talks to one Gitea server.
type Client struct {
	BaseURL  string
	Username string
	Password string
	HTTP     *http.Client
}

// ParseCloneURL extracts the API base URL and owner/repo from a Gitea
// clone URL, e.g. http://gitea.kalfda-git.svc:3000/foobar/foo-processor.git
// -> ("http://gitea.kalfda-git.svc:3000", "foobar", "foo-processor").
func ParseCloneURL(cloneURL string) (base, owner, repo string, err error) {
	u, err := url.Parse(cloneURL)
	if err != nil {
		return "", "", "", fmt.Errorf("unparseable clone URL %q: %w", cloneURL, err)
	}
	path := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", fmt.Errorf("clone URL %q does not look like <base>/<owner>/<repo>", cloneURL)
	}
	base = fmt.Sprintf("%s://%s", u.Scheme, u.Host)
	return base, parts[0], parts[1], nil
}

func (c *Client) get(path string) (int, []byte, error) {
	req, err := http.NewRequest("GET", c.BaseURL+path, nil)
	if err != nil {
		return 0, nil, err
	}
	if c.Username != "" || c.Password != "" {
		req.SetBasicAuth(c.Username, c.Password)
	}
	resp, err := c.httpc().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	return resp.StatusCode, body, err
}

func (c *Client) httpc() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// DefaultBranch returns the repository's default branch (its HEAD).
func (c *Client) DefaultBranch(owner, repo string) (string, error) {
	code, body, err := c.get(fmt.Sprintf("/api/v1/repos/%s/%s", owner, repo))
	if err != nil {
		return "", err
	}
	if code == http.StatusNotFound {
		return "", fmt.Errorf("repository %s/%s not found", owner, repo)
	}
	if code != http.StatusOK {
		return "", fmt.Errorf("repo info %s/%s: HTTP %d", owner, repo, code)
	}
	var info struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return "", err
	}
	if info.DefaultBranch == "" {
		return "", fmt.Errorf("repo info %s/%s: empty default branch", owner, repo)
	}
	return info.DefaultBranch, nil
}

// BranchSHA resolves a branch's HEAD commit id.
func (c *Client) BranchSHA(owner, repo, branch string) (string, error) {
	code, body, err := c.get(fmt.Sprintf("/api/v1/repos/%s/%s/branches/%s", owner, repo, url.PathEscape(branch)))
	if err != nil {
		return "", err
	}
	if code == http.StatusNotFound {
		return "", fmt.Errorf("branch %q not found in %s/%s", branch, owner, repo)
	}
	if code != http.StatusOK {
		return "", fmt.Errorf("branch %s/%s/%s: HTTP %d", owner, repo, branch, code)
	}
	var br struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(body, &br); err != nil {
		return "", err
	}
	return br.Commit.ID, nil
}

// RawFile fetches a file's content at a ref. An empty content with 200
// is valid (not expected for kalf.yaml, which must be non-empty).
func (c *Client) RawFile(owner, repo, ref, path string) ([]byte, error) {
	code, body, err := c.get(fmt.Sprintf("/api/v1/repos/%s/%s/raw/%s?ref=%s",
		owner, repo, path, url.QueryEscape(ref)))
	if err != nil {
		return nil, err
	}
	if code == http.StatusNotFound {
		return nil, fmt.Errorf("no %s at ref %s", path, ref)
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("raw %s@%s: HTTP %d", path, ref, code)
	}
	return body, nil
}
