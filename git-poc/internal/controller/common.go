/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"k8s.io/apimachinery/pkg/types"

	"sigs.k8s.io/controller-runtime/pkg/client"

	gitv1alpha1 "github.com/kalfda/git-poc/api/v1alpha1"
	"github.com/kalfda/git-poc/internal/gitea"
)

// NewGiteaClient builds a gitea client for the given GitServer, reading the
// admin credentials from the secret named in the spec (expected to live in
// namespace ns).
func NewGiteaClient(ctx context.Context, c client.Client, ns string, server *gitv1alpha1.GitServer) (*gitea.Client, error) {
	if server == nil {
		return nil, fmt.Errorf("no GitServer configured")
	}
	var secret corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: server.Spec.AdminSecretRef}, &secret); err != nil {
		return nil, fmt.Errorf("getting admin secret %s/%s: %w", ns, server.Spec.AdminSecretRef, err)
	}
	creds := gitea.Credentials{
		Username: string(secret.Data["username"]),
		Password: string(secret.Data["password"]),
		Token:    string(secret.Data["token"]),
	}
	if creds.Username == "" || (creds.Password == "" && creds.Token == "") {
		return nil, fmt.Errorf("admin secret %s/%s must contain username and either password or token", ns, server.Spec.AdminSecretRef)
	}
	return gitea.New(server.Spec.URL, creds), nil
}

// pickGitServer returns the GitServer the claim should be provisioned on.
// It prefers spec.gitServerRef; otherwise it falls back to the single
// GitServer known in the cluster.
func pickGitServer(ctx context.Context, c client.Client, preferred string) (*gitv1alpha1.GitServer, error) {
	var servers gitv1alpha1.GitServerList
	if err := c.List(ctx, &servers); err != nil {
		return nil, err
	}
	if preferred != "" {
		for i := range servers.Items {
			if servers.Items[i].Name == preferred {
				return &servers.Items[i], nil
			}
		}
		return nil, fmt.Errorf("GitServer %q not found", preferred)
	}
	switch len(servers.Items) {
	case 0:
		return nil, fmt.Errorf("no GitServer found in cluster")
	case 1:
		return &servers.Items[0], nil
	default:
		return nil, fmt.Errorf("multiple GitServers found, set spec.gitServerRef")
	}
}

// credentialsSecretName returns the name of the (operator-namespace) secret
// holding the generated repo credentials for the given repository.
func credentialsSecretName(repo *gitv1alpha1.Repository) string {
	return fmt.Sprintf("repo-creds-%s", repo.Name)
}
