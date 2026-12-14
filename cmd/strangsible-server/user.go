package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// userAddPasswordEnv carries the password for `user add` when no
// --password-stdin line is given; when it is unset too, add prompts on the
// terminal.
const userAddPasswordEnv = "STRANGSIBLE_USER_ADD_PASSWORD" //nolint:gosec // G101: this is the name of an environment variable, not a credential

// userCmd manages the local UI accounts stored in the database users table:
//
//	strangsible-server user add <name> [--role role]...
//	strangsible-server user update <name> [--role role] [--password-stdin]
//	strangsible-server user list
//	strangsible-server user remove <name>
//
// Accounts are provisioned out of band, not through the API. Once the first
// account exists, the web UI requires a login.
func userCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "user",
		Short: "Manage local UI accounts (stored in the database users table).",
	}
	// The accounts live in the configured database, so the subcommands
	// need the server file to find the DSN, and the password-stdin flags
	// bind to these variables.
	var serverConfigPath string
	var passwordStdinAdd, passwordStdinUpdate bool
	cmd.PersistentFlags().StringVarP(&serverConfigPath, "server-config", "s",
		"", "path to the server configuration file")
	_ = cmd.MarkPersistentFlagRequired("server-config")

	add := &cobra.Command{
		Use:   "add <name>",
		Short: "Create a UI account.",
		Long: "Create a UI account.\n\n" +
			"The password is read from --password-stdin, then from the " +
			userAddPasswordEnv + " environment variable, and otherwise prompted " +
			"for on the terminal (with confirmation).",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			passwordStdin, _ := cmd.Flags().GetBool("password-stdin")
			pw, err := passwordForAdd(passwordStdin)
			if err != nil {
				return err
			}
			roles, err := roleFlags(cmd)
			if err != nil {
				return err
			}
			hash, err := auth.HashPassword(pw)
			if err != nil {
				return err
			}
			d, err := openDB(serverConfigPath)
			if err != nil {
				return err
			}
			if err := d.Users().CreateUser(context.Background(), args[0], hash, roles...); err != nil {
				return err
			}
			fmt.Printf("created user %q\n", args[0])
			return nil
		},
	}
	add.Flags().StringSlice("role", nil, "role(s) for the account (repeatable or comma-separated)")
	add.Flags().BoolVar(&passwordStdinAdd, "password-stdin", false, "read the password from a line of stdin")

	update := &cobra.Command{
		Use:   "update <name>",
		Short: "Change a UI account's roles and/or password.",
		Long: "Change a UI account's roles or password.\n\n" +
			"--role replaces the stored roles (pass --role \"\" to clear them); " +
			"without it the roles are left untouched. The password is changed " +
			"from --password-stdin, or prompted for on the terminal (an empty " +
			"answer keeps the current password).",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var roles []string // nil leaves the stored roles untouched
			if cmd.Flags().Changed("role") {
				parsed, err := roleFlags(cmd)
				if err != nil {
					return err
				}
				roles = parsed // possibly empty: the caller asked for a change
			}
			passwordStdin, _ := cmd.Flags().GetBool("password-stdin")
			hash, err := passwordForUpdate(passwordStdin)
			if err != nil {
				return err
			}
			if roles == nil && hash == "" {
				return errors.New("nothing to change: pass --role, --password-stdin, or run on a terminal")
			}
			d, err := openDB(serverConfigPath)
			if err != nil {
				return err
			}
			if err := d.Users().UpdateUser(context.Background(), args[0], hash, roles); err != nil {
				if errors.Is(err, auth.ErrNotFound) {
					return fmt.Errorf("user %q not found", args[0])
				}
				return err
			}
			fmt.Printf("updated user %q\n", args[0])
			return nil
		},
	}
	update.Flags().StringSlice("role", nil, "replace the account's roles (repeatable or comma-separated; --role \"\" clears them)")
	update.Flags().BoolVar(&passwordStdinUpdate, "password-stdin", false, "read the new password from a line of stdin")

	list := &cobra.Command{
		Use:   "list",
		Short: "List UI accounts.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := openDB(serverConfigPath)
			if err != nil {
				return err
			}
			all, err := d.Users().ListUsers(context.Background())
			if err != nil {
				return err
			}
			for _, u := range all {
				fmt.Printf("%s\t%s\n", u.Name, strings.Join(u.Roles, ", "))
			}
			return nil
		},
	}

	remove := &cobra.Command{
		Use:   "remove <name>",
		Short: "Delete a UI account.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := openDB(serverConfigPath)
			if err != nil {
				return err
			}
			if err := d.Users().RemoveUser(context.Background(), args[0]); err != nil {
				if errors.Is(err, auth.ErrNotFound) {
					return fmt.Errorf("user %q not found", args[0])
				}
				return err
			}
			fmt.Printf("removed user %q\n", args[0])
			return nil
		},
	}

	cmd.AddCommand(add, update, list, remove)
	return cmd
}

// passwordForAdd resolves the password for `user add`: the --password-stdin
// line first, then the environment variable, then an interactive prompt.
func passwordForAdd(passwordStdin bool) (string, error) {
	if passwordStdin {
		pw := readPasswordStdin()
		if pw == "" {
			return "", errors.New("the password must not be empty")
		}
		return pw, nil
	}
	if pw := os.Getenv(userAddPasswordEnv); pw != "" {
		return pw, nil
	}
	return promptPassword(true)
}

// passwordForUpdate resolves the new password for `user update`. It returns
// an empty hash when the password should not change.
func passwordForUpdate(passwordStdin bool) (string, error) {
	var pw string
	var err error
	switch {
	case passwordStdin:
		pw = readPasswordStdin()
		if pw == "" {
			return "", errors.New("the new password must not be empty")
		}
	case term.IsTerminal(int(os.Stdin.Fd())):
		pw, err = promptPassword(false) // an empty answer keeps the password
		if err != nil {
			return "", err
		}
	default:
		return "", nil // no way to enter a password here: leave it unchanged
	}
	if pw == "" {
		return "", nil
	}
	hash, err := auth.HashPassword(pw)
	if err != nil {
		return "", err
	}
	return hash, nil
}

// promptPassword reads a password from the terminal, hidden, with a
// confirmation line. When require is true an empty password is rejected; when
// false an empty first line means "no password" and returns immediately.
func promptPassword(require bool) (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", fmt.Errorf("stdin is not a terminal: set %s or use --password-stdin", userAddPasswordEnv)
	}
	for {
		pw, err := readHiddenPassword("New password: ")
		if err != nil {
			return "", err
		}
		if pw == "" && !require {
			return "", nil // keep the current password
		}
		if pw == "" {
			fmt.Fprintln(os.Stderr, "the password must not be empty")
			continue
		}
		confirm, err := readHiddenPassword("Confirm password: ")
		if err != nil {
			return "", err
		}
		if pw != confirm {
			fmt.Fprintln(os.Stderr, "the passwords do not match, try again")
			continue
		}
		return pw, nil
	}
}

// readHiddenPassword prints prompt and reads one hidden line from the
// terminal.
func readHiddenPassword(prompt string) (string, error) {
	// The prompt belongs on stderr so pipelines stay clean.
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

// roleFlags parses and validates the --role flag values.
func roleFlags(cmd *cobra.Command) ([]string, error) {
	raw, err := cmd.Flags().GetStringSlice("role")
	if err != nil {
		return nil, err
	}
	roles := make([]string, 0, len(raw))
	for _, r := range raw {
		role, err := auth.ParseRole(r)
		if err != nil {
			return nil, fmt.Errorf("invalid --role: %w", err)
		}
		roles = append(roles, string(role))
	}
	return roles, nil
}

// openDB opens the configured server database.
func openDB(serverConfigPath string) (*store.DB, error) {
	conf, err := cfg.LoadServer(serverConfigPath)
	if err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}
	d, err := store.Open(context.Background(), conf.Database.DSN)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	return d, nil
}

// readPasswordStdin reads one line from stdin and strips the trailing
// newline (and carriage return).
func readPasswordStdin() string {
	sc := bufio.NewScanner(os.Stdin)
	if !sc.Scan() {
		return ""
	}
	return strings.TrimRight(sc.Text(), "\r\n")
}
