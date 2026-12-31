// Command strangsible-client is the client CLI for Strangsible: it handles browser
// login for short-lived API tokens and manages project secrets (CRUD and batch
// import/export with the strangsible_secret lookup plugin's local YAML file).
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/kakwa/strangsible/version"
	"github.com/spf13/cobra"
)

const (
	envURL       = "STRANGSIBLE_URL"
	envToken     = "STRANGSIBLE_TOKEN" //nolint:gosec // environment variable name, not a credential
	envProject   = "STRANGSIBLE_PROJECT"
	envLocalFile = "STRANGSIBLE_LOCAL_FILE"
	envInsecure  = "STRANGSIBLE_INSECURE"

	defaultLocalFile = "strangsible-secrets.yml"
)

type cliOptions struct {
	url      string
	token    string
	project  string
	insecure bool
}

func main() {
	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	opts := &cliOptions{}
	root := &cobra.Command{
		Use:           "strangsible-client",
		Short:         "Strangsible client CLI.",
		SilenceErrors: true,
		SilenceUsage:  true,
	}

	root.PersistentFlags().StringVarP(&opts.url, "url", "u", "", "Strangsible server URL (env: STRANGSIBLE_URL)")
	root.PersistentFlags().StringVarP(&opts.token, "token", "t", "", "Strangsible API bearer token (env: STRANGSIBLE_TOKEN)")
	root.PersistentFlags().StringVarP(&opts.project, "project", "p", "", "Project name (env: STRANGSIBLE_PROJECT)")
	root.PersistentFlags().BoolVarP(&opts.insecure, "insecure", "k", false, "Skip TLS certificate verification (env: STRANGSIBLE_INSECURE)")

	root.AddCommand(newLoginCmd(opts))
	root.AddCommand(newSecretsCmd(opts))
	root.AddCommand(newVersionCmd())
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the CLI version and build information.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version.String())
			return err
		},
	}
}

func commandContext(cmd *cobra.Command) context.Context {
	if cmd != nil && cmd.Context() != nil {
		return cmd.Context()
	}
	return context.Background()
}

func (o *cliOptions) resolveURL() (string, error) {
	u := strings.TrimSpace(o.url)
	if u == "" {
		u = strings.TrimSpace(os.Getenv(envURL))
	}
	if u == "" {
		return "", fmt.Errorf("server URL is required: pass --url or set %s", envURL)
	}
	return strings.TrimRight(u, "/"), nil
}

func (o *cliOptions) resolveToken() string {
	if t := strings.TrimSpace(o.token); t != "" {
		return t
	}
	return strings.TrimSpace(os.Getenv(envToken))
}

func (o *cliOptions) resolveProject() (string, error) {
	p := strings.TrimSpace(o.project)
	if p == "" {
		p = strings.TrimSpace(os.Getenv(envProject))
	}
	if p == "" {
		return "", fmt.Errorf("project is required: pass --project or set %s", envProject)
	}
	return p, nil
}

func (o *cliOptions) resolveInsecure() bool {
	if o.insecure {
		return true
	}
	return isTruthy(os.Getenv(envInsecure))
}

func isTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func (o *cliOptions) newClient() (*apiClient, error) {
	baseURL, err := o.resolveURL()
	if err != nil {
		return nil, err
	}
	return newAPIClient(baseURL, o.resolveToken(), o.resolveInsecure()), nil
}
