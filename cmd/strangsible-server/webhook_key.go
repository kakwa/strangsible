package main

import (
	"errors"
	"fmt"

	"github.com/kakwa/strangsible/model"
	"github.com/spf13/cobra"
)

// webhookKeyCmd manages project-scoped webhook keys stored in the database.
func webhookKeyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "webhook-key",
		Short: "Manage project-scoped webhook keys.",
	}
	var serverConfigPath string
	cmd.PersistentFlags().StringVarP(&serverConfigPath, "server-config", "s",
		"", "path to the server configuration file")
	_ = cmd.MarkPersistentFlagRequired("server-config")

	generate := &cobra.Command{
		Use:     "generate <project> <name>",
		Aliases: []string{"create", "add"},
		Short:   "Generate a new webhook key for a project.",
		Long: "Generate a new project-scoped webhook key and print the raw key to stdout.\n\n" +
			"The raw key is only printed once; only its SHA-256 hash is stored in the database.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, name := args[0], args[1]
			d, err := openDB(serverConfigPath)
			if err != nil {
				return err
			}
			defer func() { _ = d.Close() }()

			ctx := commandContext(cmd)
			projectID, err := d.ProjectID(ctx, project)
			if err != nil {
				return err
			}
			raw, _, err := d.CreateWebhookKey(ctx, projectID, name)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), raw)
			return err
		},
	}

	deleteCmd := &cobra.Command{
		Use:     "delete <project> <name>",
		Aliases: []string{"remove", "rm"},
		Short:   "Delete a webhook key from a project.",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, name := args[0], args[1]
			d, err := openDB(serverConfigPath)
			if err != nil {
				return err
			}
			defer func() { _ = d.Close() }()

			ctx := commandContext(cmd)
			projectID, err := d.ProjectID(ctx, project)
			if err != nil {
				return err
			}
			if err := d.DeleteWebhookKey(ctx, projectID, name); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("webhook key %q not found in project %q", name, project)
				}
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "deleted webhook key %q from project %q\n", name, project)
			return err
		},
	}

	cmd.AddCommand(generate, deleteCmd)
	return cmd
}
