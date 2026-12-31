package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

func newSecretsCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "secrets",
		Aliases: []string{"secret"},
		Short:   "Manage project secrets (CRUD and local YAML batch import/export).",
	}

	cmd.AddCommand(
		newSecretsListCmd(opts),
		newSecretsGetCmd(opts),
		newSecretsCreateCmd(opts),
		newSecretsUpdateCmd(opts),
		newSecretsSetCmd(opts),
		newSecretsDeleteCmd(opts),
		newSecretsImportCmd(opts),
		newSecretsExportCmd(opts),
	)
	return cmd
}

func newSecretsListCmd(opts *cliOptions) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List secrets stored for a project.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, err := opts.resolveProject()
			if err != nil {
				return err
			}
			client, err := opts.newClient()
			if err != nil {
				return err
			}
			items, err := client.ListSecrets(commandContext(cmd), project)
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), items)
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tVERSIONS\tSOURCE\tUPDATED")
			for _, it := range items {
				source := "store"
				if it.FromConfig {
					source = "config"
				}
				updated := "-"
				if !it.UpdatedAt.IsZero() {
					updated = it.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z")
				}
				fmt.Fprintf(w, "%s\t%d\t%s\t%s\n", it.Name, len(it.Values), source, updated)
			}
			return w.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output secrets as JSON")
	return cmd
}

func newSecretsGetCmd(opts *cliOptions) *cobra.Command {
	var (
		allValues bool
		asJSON    bool
	)
	cmd := &cobra.Command{
		Use:   "get <name>",
		Short: "Read a secret's current value (or all values with --all).",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := opts.resolveProject()
			if err != nil {
				return err
			}
			client, err := opts.newClient()
			if err != nil {
				return err
			}
			item, err := client.GetSecret(commandContext(cmd), project, args[0])
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), item)
			}
			if len(item.Values) == 0 {
				return fmt.Errorf("secret %q has no values", item.Name)
			}
			if allValues {
				for _, v := range item.Values {
					fmt.Fprintln(cmd.OutOrStdout(), v)
				}
				return nil
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), item.Values[len(item.Values)-1])
			return err
		},
	}
	cmd.Flags().BoolVar(&allValues, "all", false, "Print all stored values (one per line)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output full secret object as JSON")
	return cmd
}

func newSecretsCreateCmd(opts *cliOptions) *cobra.Command {
	var (
		values   []string
		settings string
	)
	cmd := &cobra.Command{
		Use:   "create <name> [value]",
		Short: "Create a new secret in a project.",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := opts.resolveProject()
			if err != nil {
				return err
			}
			client, err := opts.newClient()
			if err != nil {
				return err
			}
			vals, err := collectSecretValues(cmd, args[1:], values)
			if err != nil {
				return err
			}
			rawSettings, err := parseSettingsJSON(settings)
			if err != nil {
				return err
			}
			if err := client.CreateSecret(commandContext(cmd), project, args[0], vals, rawSettings); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created secret %q in project %q.\n", args[0], project)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&values, "value", nil, "Secret value (repeatable; defaults to positional arg or stdin)")
	cmd.Flags().StringVar(&settings, "settings", "", "Optional JSON settings object")
	return cmd
}

func newSecretsUpdateCmd(opts *cliOptions) *cobra.Command {
	var (
		values   []string
		settings string
	)
	cmd := &cobra.Command{
		Use:   "update <name> [value]",
		Short: "Rotate/update an existing secret in a project.",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := opts.resolveProject()
			if err != nil {
				return err
			}
			client, err := opts.newClient()
			if err != nil {
				return err
			}
			vals, err := collectSecretValues(cmd, args[1:], values)
			if err != nil {
				return err
			}
			rawSettings, err := parseSettingsJSON(settings)
			if err != nil {
				return err
			}
			if err := client.UpdateSecret(commandContext(cmd), project, args[0], vals, rawSettings); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Updated secret %q in project %q.\n", args[0], project)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&values, "value", nil, "Secret value (repeatable; defaults to positional arg or stdin)")
	cmd.Flags().StringVar(&settings, "settings", "", "Optional JSON settings object")
	return cmd
}

func newSecretsSetCmd(opts *cliOptions) *cobra.Command {
	var (
		values   []string
		settings string
	)
	cmd := &cobra.Command{
		Use:   "set <name> [value]",
		Short: "Create a secret, or update it if it already exists.",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := opts.resolveProject()
			if err != nil {
				return err
			}
			client, err := opts.newClient()
			if err != nil {
				return err
			}
			vals, err := collectSecretValues(cmd, args[1:], values)
			if err != nil {
				return err
			}
			rawSettings, err := parseSettingsJSON(settings)
			if err != nil {
				return err
			}
			ctx := commandContext(cmd)
			if err := client.CreateSecret(ctx, project, args[0], vals, rawSettings); err != nil {
				if !isStatus(err, http.StatusConflict) {
					return err
				}
				if err := client.UpdateSecret(ctx, project, args[0], vals, rawSettings); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Updated secret %q in project %q.\n", args[0], project)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created secret %q in project %q.\n", args[0], project)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&values, "value", nil, "Secret value (repeatable; defaults to positional arg or stdin)")
	cmd.Flags().StringVar(&settings, "settings", "", "Optional JSON settings object")
	return cmd
}

func newSecretsDeleteCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:     "delete <name>",
		Aliases: []string{"rm"},
		Short:   "Delete a secret from a project.",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := opts.resolveProject()
			if err != nil {
				return err
			}
			client, err := opts.newClient()
			if err != nil {
				return err
			}
			if err := client.DeleteSecret(commandContext(cmd), project, args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted secret %q from project %q.\n", args[0], project)
			return nil
		},
	}
}

func newSecretsImportCmd(opts *cliOptions) *cobra.Command {
	var (
		update bool
		dryRun bool
	)
	cmd := &cobra.Command{
		Use:     "import [file]",
		Aliases: []string{"load"},
		Short:   "Batch load secrets from a strangsible_secret local YAML file.",
		Long: "Reads a YAML mapping of secret names to string or list-of-string values " +
			"(the format used by the strangsible_secret Ansible lookup plugin in " +
			"STRANGSIBLE_LOCAL mode) and uploads them to the project. Defaults to " +
			"STRANGSIBLE_LOCAL_FILE or ./strangsible-secrets.yml.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := opts.resolveProject()
			if err != nil {
				return err
			}
			client, err := opts.newClient()
			if err != nil {
				return err
			}
			path := resolveLocalSecretFile(args)
			entries, err := readLocalSecretsYAML(path)
			if err != nil {
				return err
			}

			names := make([]string, 0, len(entries))
			for k := range entries {
				names = append(names, k)
			}
			sort.Strings(names)

			ctx := commandContext(cmd)
			out := cmd.OutOrStdout()
			var created, updated, skipped int

			for _, name := range names {
				vals := entries[name]
				if dryRun {
					fmt.Fprintf(out, "[dry-run] would upload %s (%d value(s))\n", name, len(vals))
					continue
				}
				if err := client.CreateSecret(ctx, project, name, vals, nil); err != nil {
					if isStatus(err, http.StatusConflict) {
						if !update {
							skipped++
							fmt.Fprintf(out, "skipped %s (already exists; pass --update to rotate)\n", name)
							continue
						}
						if err := client.UpdateSecret(ctx, project, name, vals, nil); err != nil {
							return fmt.Errorf("update %q: %w", name, err)
						}
						updated++
						fmt.Fprintf(out, "updated %s\n", name)
						continue
					}
					return fmt.Errorf("create %q: %w", name, err)
				}
				created++
				fmt.Fprintf(out, "created %s\n", name)
			}

			if !dryRun {
				fmt.Fprintf(out, "Done: %d created, %d updated, %d skipped.\n", created, updated, skipped)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&update, "update", false, "Update/rotate secrets that already exist on the server")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print secrets that would be uploaded without modifying the server")
	return cmd
}

func newSecretsExportCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "export [file]",
		Short: "Export project secrets to a local YAML file (0600) or stdout (-).",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := opts.resolveProject()
			if err != nil {
				return err
			}
			client, err := opts.newClient()
			if err != nil {
				return err
			}
			items, err := client.ListSecrets(commandContext(cmd), project)
			if err != nil {
				return err
			}

			data := make(map[string]any, len(items))
			for _, it := range items {
				if len(it.Values) == 0 {
					continue
				}
				data[it.Name] = it.Values[len(it.Values)-1]
			}
			raw, err := yaml.Marshal(data)
			if err != nil {
				return err
			}

			path := resolveLocalSecretFile(args)
			if path == "-" {
				_, err = cmd.OutOrStdout().Write(raw)
				return err
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Exported %d secret(s) to %s (mode 0600).\n", len(data), path)
			return nil
		},
	}
	return cmd
}

func resolveLocalSecretFile(args []string) string {
	if len(args) > 0 && strings.TrimSpace(args[0]) != "" {
		return args[0]
	}
	if env := strings.TrimSpace(os.Getenv(envLocalFile)); env != "" {
		return env
	}
	return defaultLocalFile
}

// readLocalSecretsYAML parses the YAML format used by strangsible_secret.py:
// a top-level mapping where each value is either a scalar string or a list of
// strings.
func readLocalSecretsYAML(path string) (map[string][]string, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // user-specified local secrets file path
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	out := make(map[string][]string, len(doc))
	for name, v := range doc {
		vals, err := normalizeYAMLValues(name, v)
		if err != nil {
			return nil, err
		}
		out[name] = vals
	}
	return out, nil
}

func normalizeYAMLValues(name string, raw any) ([]string, error) {
	switch v := raw.(type) {
	case nil:
		return nil, fmt.Errorf("secret %q in YAML file has no value", name)
	case string:
		if v == "" {
			return nil, fmt.Errorf("secret %q in YAML file is empty", name)
		}
		return []string{v}, nil
	case []any:
		vals := make([]string, 0, len(v))
		for _, item := range v {
			if item == nil {
				continue
			}
			s := fmt.Sprint(item)
			if s != "" {
				vals = append(vals, s)
			}
		}
		if len(vals) == 0 {
			return nil, fmt.Errorf("secret %q in YAML file has no values", name)
		}
		return vals, nil
	default:
		s := fmt.Sprint(v)
		if s == "" {
			return nil, fmt.Errorf("secret %q in YAML file is empty", name)
		}
		return []string{s}, nil
	}
}

func collectSecretValues(cmd *cobra.Command, posArgs []string, flagValues []string) ([]string, error) {
	var vals []string
	vals = append(vals, flagValues...)
	vals = append(vals, posArgs...)
	if len(vals) == 0 {
		raw, err := io.ReadAll(cmd.InOrStdin())
		if err != nil {
			return nil, fmt.Errorf("read secret value from stdin: %w", err)
		}
		trimmed := strings.TrimRight(string(raw), "\r\n")
		if trimmed != "" {
			vals = append(vals, trimmed)
		}
	}
	if len(vals) == 0 {
		return nil, fmt.Errorf("at least one secret value is required (pass as argument, --value, or stdin)")
	}
	return vals, nil
}

func parseSettingsJSON(raw string) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if !json.Valid([]byte(trimmed)) {
		return nil, fmt.Errorf("--settings must be valid JSON")
	}
	return json.RawMessage(trimmed), nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
