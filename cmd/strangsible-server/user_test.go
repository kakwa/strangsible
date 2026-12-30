package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/sys/unix"
)

// testEncKey is a valid base64-encoded 32-byte AES key for test server configs.
const testEncKey = "RvqhTgfr7wvM1hvh3GEG8gUr8nBMdYCsxTndUXidwkw="

// writeServerConfig writes a minimal valid server.yml pointing at dsn and
// returns its path.
func writeServerConfig(t GinkgoTInterface, dsn string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.yml")
	content := fmt.Sprintf("database:\n  dsn: %q\nencryption:\n  key: %s\n", dsn, testEncKey)
	Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	return path
}

// newSQLiteConfig creates a temporary SQLite database path and matching
// server.yml, returning (configPath, dsn).
func newSQLiteConfig(t GinkgoTInterface) (string, string) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "users.db")
	return writeServerConfig(t, dsn), dsn
}

// openUserStore opens the store at dsn and registers cleanup.
func openUserStore(t GinkgoTInterface, dsn string) *store.DB {
	t.Helper()
	d, err := store.Open(context.Background(), dsn)
	Expect(err).ToNot(HaveOccurred())
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// runUserCmd executes userCmd() with piped stdin/stdout/stderr and optional
// environment overrides. STRANGSIBLE_USER_ADD_PASSWORD is always cleared first
// unless explicitly set in env.
func runUserCmd(t GinkgoTInterface, args []string, stdin string, env map[string]string) (stdout, stderr string, err error) {
	t.Helper()

	origIn, origOut, origErr := os.Stdin, os.Stdout, os.Stderr
	defer func() {
		os.Stdin, os.Stdout, os.Stderr = origIn, origOut, origErr
	}()

	inR, inW, pipeErr := os.Pipe()
	Expect(pipeErr).ToNot(HaveOccurred())
	outR, outW, pipeErr := os.Pipe()
	Expect(pipeErr).ToNot(HaveOccurred())
	errR, errW, pipeErr := os.Pipe()
	Expect(pipeErr).ToNot(HaveOccurred())

	_, writeErr := io.WriteString(inW, stdin)
	Expect(writeErr).ToNot(HaveOccurred())
	Expect(inW.Close()).To(Succeed())

	os.Stdin, os.Stdout, os.Stderr = inR, outW, errW

	var outBuf, errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&outBuf, outR)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&errBuf, errR)
	}()

	restoreEnv := applyTempEnv(env)
	defer restoreEnv()

	cmd := userCmd()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetArgs(args)
	err = cmd.Execute()

	_ = outW.Close()
	_ = errW.Close()
	_ = inR.Close()
	wg.Wait()
	_ = outR.Close()
	_ = errR.Close()

	return outBuf.String(), errBuf.String(), err
}

// openPTY allocates a Linux master/slave pseudo-terminal pair with ECHO
// disabled on the slave so pre-queued or prompt-driven test input is not echoed
// back to the master.
func openPTY(t GinkgoTInterface) (master, slave *os.File) {
	t.Helper()
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skip(fmt.Sprintf("cannot open /dev/ptmx: %v", err))
	}
	if err := unix.IoctlSetPointerInt(masterFD, unix.TIOCSPTLCK, 0); err != nil {
		_ = unix.Close(masterFD)
		t.Fatalf("unlock pty: %v", err)
	}
	ptn, err := unix.IoctlGetInt(masterFD, unix.TIOCGPTN)
	if err != nil {
		_ = unix.Close(masterFD)
		t.Fatalf("get pty number: %v", err)
	}
	slavePath := fmt.Sprintf("/dev/pts/%d", ptn)
	slaveFD, err := unix.Open(slavePath, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
	if err != nil {
		_ = unix.Close(masterFD)
		t.Fatalf("open pty slave %q: %v", slavePath, err)
	}
	if termios, err := unix.IoctlGetTermios(slaveFD, unix.TCGETS); err == nil {
		termios.Lflag &^= unix.ECHO
		_ = unix.IoctlSetTermios(slaveFD, unix.TCSETS, termios)
	}
	return os.NewFile(uintptr(masterFD), "/dev/ptmx"), os.NewFile(uintptr(slaveFD), slavePath)
}

// runUserCmdPTY executes userCmd() with os.Stdin attached to a real Linux PTY
// slave, feeding one line from responses for each password prompt emitted on
// stderr. When responses is exhausted at a prompt, the master end is closed so
// term.ReadPassword observes an error instead of blocking.
func runUserCmdPTY(t GinkgoTInterface, args []string, responses []string, env map[string]string) (stdout, stderr string, err error) {
	t.Helper()

	master, slave := openPTY(t)
	var masterOnce sync.Once
	closeMaster := func() {
		masterOnce.Do(func() { _ = master.Close() })
	}
	defer closeMaster()
	defer func() { _ = slave.Close() }()

	origIn, origOut, origErr := os.Stdin, os.Stdout, os.Stderr
	defer func() {
		os.Stdin, os.Stdout, os.Stderr = origIn, origOut, origErr
	}()

	outR, outW, pipeErr := os.Pipe()
	Expect(pipeErr).ToNot(HaveOccurred())
	errR, errW, pipeErr := os.Pipe()
	Expect(pipeErr).ToNot(HaveOccurred())

	os.Stdin, os.Stdout, os.Stderr = slave, outW, errW

	var outBuf, errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&outBuf, outR)
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, 256)
		handled := 0
		for {
			n, rerr := errR.Read(buf)
			if n > 0 {
				errBuf.Write(buf[:n])
				cur := errBuf.String()
				prompts := strings.Count(cur, "New password: ") + strings.Count(cur, "Confirm password: ")
				for handled < prompts {
					if handled < len(responses) {
						_, _ = io.WriteString(master, responses[handled]+"\n")
					} else {
						closeMaster()
					}
					handled++
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	restoreEnv := applyTempEnv(env)
	defer restoreEnv()

	cmd := userCmd()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetArgs(args)
	err = cmd.Execute()

	_ = outW.Close()
	_ = errW.Close()
	wg.Wait()
	_ = outR.Close()
	_ = errR.Close()

	return outBuf.String(), errBuf.String(), err
}

// applyTempEnv clears userAddPasswordEnv and applies overrides, returning a
// cleanup function that restores the previous environment state.
func applyTempEnv(overrides map[string]string) func() {
	keys := map[string]struct{}{userAddPasswordEnv: {}}
	for k := range overrides {
		keys[k] = struct{}{}
	}
	type saved struct {
		val string
		ok  bool
	}
	prev := make(map[string]saved, len(keys))
	for k := range keys {
		v, ok := os.LookupEnv(k)
		prev[k] = saved{val: v, ok: ok}
	}
	_ = os.Unsetenv(userAddPasswordEnv)
	for k, v := range overrides {
		_ = os.Setenv(k, v)
	}
	return func() {
		for k, s := range prev {
			if s.ok {
				_ = os.Setenv(k, s.val)
			} else {
				_ = os.Unsetenv(k)
			}
		}
	}
}

var _ = Describe("user CLI commands", func() {
	Describe("add", func() {
		It("creates a user with --password-stdin and verifies the stored hash", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "alice"},
				"s3cret-pass\r\n", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"alice\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Name).To(Equal("alice"))
			Expect(u.Roles).To(BeEmpty())
			Expect(auth.VerifyPassword(u.Hash, "s3cret-pass")).To(BeTrue())
			Expect(auth.VerifyPassword(u.Hash, "wrong")).To(BeFalse())
		})

		It("reads the password from STRANGSIBLE_USER_ADD_PASSWORD and gives --password-stdin precedence", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "alice"},
				"", map[string]string{userAddPasswordEnv: "from-env"})
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"alice\"\n"))

			stdout, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "bob"},
				"from-stdin\n", map[string]string{userAddPasswordEnv: "from-env"})
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"bob\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			alice, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(auth.VerifyPassword(alice.Hash, "from-env")).To(BeTrue())

			bob, err := d.Users().GetUser(context.Background(), "bob")
			Expect(err).ToNot(HaveOccurred())
			Expect(auth.VerifyPassword(bob.Hash, "from-stdin")).To(BeTrue())
			Expect(auth.VerifyPassword(bob.Hash, "from-env")).To(BeFalse())
		})

		It("accepts repeatable, comma-separated and mixed-case --role flags", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "Admin,user", "--role", " secret-manager ", "alice"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"admin", "user", "secret-manager"}))
		})

		It("prompts on a terminal, retries empty and mismatched passwords, then creates the user", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			stdout, stderr, err := runUserCmdPTY(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--role", "admin", "alice"},
				[]string{"", "first-try", "mismatch", "tty-secret", "tty-secret"},
				nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"alice\"\n"))
			Expect(stderr).To(ContainSubstring("New password: "))
			Expect(stderr).To(ContainSubstring("the password must not be empty"))
			Expect(stderr).To(ContainSubstring("Confirm password: "))
			Expect(stderr).To(ContainSubstring("the passwords do not match, try again"))

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"admin"}))
			Expect(auth.VerifyPassword(u.Hash, "tty-secret")).To(BeTrue())
		})

		It("fails cleanly when the terminal closes during the initial or confirmation prompt", func() {
			cfgPath, _ := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmdPTY(GinkgoT(),
				[]string{"add", "-s", cfgPath, "alice"},
				nil, nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("read password"))

			_, _, err = runUserCmdPTY(GinkgoT(),
				[]string{"add", "-s", cfgPath, "alice"},
				[]string{"only-first-line"}, nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("read password"))
		})

		It("rejects empty --password-stdin, non-terminal stdin without env, invalid roles, duplicates and bad inputs", func() {
			cfgPath, _ := newSQLiteConfig(GinkgoT())

			// Empty --password-stdin.
			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("the password must not be empty")))

			// Non-terminal stdin with neither --password-stdin nor env var.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "alice"},
				"ignored\n", nil)
			Expect(err).To(MatchError(And(
				ContainSubstring("stdin is not a terminal"),
				ContainSubstring(userAddPasswordEnv),
				ContainSubstring("--password-stdin"),
			)))

			// Invalid role.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "root", "alice"},
				"pw\n", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid --role")))

			// Missing required -s flag.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "--password-stdin", "alice"},
				"pw\n", nil)
			Expect(err).To(HaveOccurred())

			// Missing username argument.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin"},
				"pw\n", nil)
			Expect(err).To(HaveOccurred())

			// Invalid server config path.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", filepath.Join(GinkgoT().TempDir(), "missing.yml"), "--password-stdin", "alice"},
				"pw\n", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid configuration")))

			// Blank username.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "   "},
				"pw\n", nil)
			Expect(err).To(HaveOccurred())

			// Duplicate username.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "alice"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "alice"},
				"pw2\n", nil)
			Expect(err).To(MatchError(ContainSubstring("already exists")))
		})
	})

	Describe("list", func() {
		It("prints nothing for an empty database and lists users alphabetically with roles", func() {
			cfgPath, _ := newSQLiteConfig(GinkgoT())

			stdout, _, err := runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(BeEmpty())

			// Insert out of alphabetical order to verify sorted output.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "viewer", "carol"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "admin,user", "alice"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "bob"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err = runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("alice\tadmin, user\nbob\t\ncarol\tviewer\n"))
		})

		It("rejects unexpected positional arguments and invalid configs", func() {
			cfgPath, _ := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath, "extra"}, "", nil)
			Expect(err).To(HaveOccurred())

			_, _, err = runUserCmd(GinkgoT(),
				[]string{"list", "-s", filepath.Join(GinkgoT().TempDir(), "missing.yml")}, "", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid configuration")))
		})
	})

	Describe("update", func() {
		It("updates roles without changing the password, and clears roles with --role \"\"", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "viewer", "alice"},
				"initial-pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "admin", "--role", "user", "alice"},
				"", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"admin", "user"}))
			Expect(auth.VerifyPassword(u.Hash, "initial-pw")).To(BeTrue())

			// Passing --role "" clears the stored roles while preserving the password.
			stdout, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "", "alice"},
				"", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))

			u, err = d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(BeEmpty())
			Expect(auth.VerifyPassword(u.Hash, "initial-pw")).To(BeTrue())
		})

		It("updates the password via --password-stdin without touching roles, and supports updating both", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "user", "alice"},
				"old-pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--password-stdin", "alice"},
				"new-pw\n", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"user"}))
			Expect(auth.VerifyPassword(u.Hash, "new-pw")).To(BeTrue())
			Expect(auth.VerifyPassword(u.Hash, "old-pw")).To(BeFalse())

			// Update both roles and password in a single invocation.
			stdout, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "secret-manager", "--password-stdin", "alice"},
				"third-pw\n", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))

			u, err = d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"secret-manager"}))
			Expect(auth.VerifyPassword(u.Hash, "third-pw")).To(BeTrue())
			Expect(auth.VerifyPassword(u.Hash, "new-pw")).To(BeFalse())
		})

		It("supports interactive terminal password updates and empty answers that keep the current password", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "viewer", "alice"},
				"pw-1\n", nil)
			Expect(err).ToNot(HaveOccurred())

			// Blank answer on a TTY keeps the current password; with --role, roles still update.
			stdout, stderr, err := runUserCmdPTY(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "user", "alice"},
				[]string{""}, nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))
			Expect(stderr).To(ContainSubstring("New password: "))

			d := openUserStore(GinkgoT(), dsn)
			u, err := d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"user"}))
			Expect(auth.VerifyPassword(u.Hash, "pw-1")).To(BeTrue())

			// Blank answer without --role reports nothing to change.
			_, _, err = runUserCmdPTY(GinkgoT(),
				[]string{"update", "-s", cfgPath, "alice"},
				[]string{""}, nil)
			Expect(err).To(MatchError(ContainSubstring("nothing to change")))

			// Entering a new password + confirmation updates the password and keeps roles.
			stdout, _, err = runUserCmdPTY(GinkgoT(),
				[]string{"update", "-s", cfgPath, "alice"},
				[]string{"pw-2", "pw-2"}, nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"alice\"\n"))

			u, err = d.Users().GetUser(context.Background(), "alice")
			Expect(err).ToNot(HaveOccurred())
			Expect(u.Roles).To(Equal([]string{"user"}))
			Expect(auth.VerifyPassword(u.Hash, "pw-2")).To(BeTrue())
			Expect(auth.VerifyPassword(u.Hash, "pw-1")).To(BeFalse())

			// Closed terminal returns a read error.
			_, _, err = runUserCmdPTY(GinkgoT(),
				[]string{"update", "-s", cfgPath, "alice"},
				nil, nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("read password"))
		})

		It("rejects no-op updates, empty --password-stdin, invalid roles, unknown users and bad configs", func() {
			cfgPath, _ := newSQLiteConfig(GinkgoT())

			// Nothing to change on a non-terminal without flags.
			_, _, err := runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("nothing to change")))

			// Empty --password-stdin.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--password-stdin", "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("the new password must not be empty")))

			// Invalid role.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "superuser", "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid --role")))

			// Nonexistent user.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "admin", "ghost"},
				"", nil)
			Expect(err).To(MatchError(`user "ghost" not found`))

			// Invalid server config.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", filepath.Join(GinkgoT().TempDir(), "missing.yml"), "--role", "admin", "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid configuration")))
		})
	})

	Describe("remove", func() {
		It("deletes an existing user and reports not found for missing users", func() {
			cfgPath, dsn := newSQLiteConfig(GinkgoT())

			_, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "admin", "alice"},
				"pw\n", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"remove", "-s", cfgPath, "alice"},
				"", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("removed user \"alice\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			_, err = d.Users().GetUser(context.Background(), "alice")
			Expect(err).To(MatchError(auth.ErrNotFound))

			// Removing again reports not found.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"remove", "-s", cfgPath, "alice"},
				"", nil)
			Expect(err).To(MatchError(`user "alice" not found`))

			// Invalid server config.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"remove", "-s", filepath.Join(GinkgoT().TempDir(), "missing.yml"), "alice"},
				"", nil)
			Expect(err).To(MatchError(ContainSubstring("invalid configuration")))
		})
	})

	Describe("PostgreSQL lifecycle", func() {
		It("runs add, list, update and remove against a PostgreSQL database", func() {
			dsn := testutil.TestDSN(GinkgoT(), "user-cli")
			cfgPath := writeServerConfig(GinkgoT(), dsn)

			stdout, _, err := runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "--role", "admin,user", "alice"},
				"pg-secret\n", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"alice\"\n"))

			stdout, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--role", "viewer", "bob"},
				"", map[string]string{userAddPasswordEnv: "bob-env-pw"})
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("created user \"bob\"\n"))

			// Duplicate add fails on PostgreSQL unique constraint.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"add", "-s", cfgPath, "--password-stdin", "alice"},
				"other\n", nil)
			Expect(err).To(MatchError(ContainSubstring("already exists")))

			stdout, _, err = runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("alice\tadmin, user\nbob\tviewer\n"))

			stdout, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "secret-manager", "--password-stdin", "bob"},
				"bob-new-pw\n", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("updated user \"bob\"\n"))

			d := openUserStore(GinkgoT(), dsn)
			bob, err := d.Users().GetUser(context.Background(), "bob")
			Expect(err).ToNot(HaveOccurred())
			Expect(bob.Roles).To(Equal([]string{"secret-manager"}))
			Expect(auth.VerifyPassword(bob.Hash, "bob-new-pw")).To(BeTrue())
			Expect(auth.VerifyPassword(bob.Hash, "bob-env-pw")).To(BeFalse())

			// Clear roles on bob.
			_, _, err = runUserCmd(GinkgoT(),
				[]string{"update", "-s", cfgPath, "--role", "", "bob"},
				"", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err = runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("alice\tadmin, user\nbob\t\n"))

			// Remove both users and confirm the list is empty.
			stdout, _, err = runUserCmd(GinkgoT(), []string{"remove", "-s", cfgPath, "alice"}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal("removed user \"alice\"\n"))

			_, _, err = runUserCmd(GinkgoT(), []string{"remove", "-s", cfgPath, "alice"}, "", nil)
			Expect(err).To(MatchError(`user "alice" not found`))

			_, _, err = runUserCmd(GinkgoT(), []string{"remove", "-s", cfgPath, "bob"}, "", nil)
			Expect(err).ToNot(HaveOccurred())

			stdout, _, err = runUserCmd(GinkgoT(), []string{"list", "-s", cfgPath}, "", nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(BeEmpty())
		})
	})
})
