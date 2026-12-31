package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
)

const defaultLoginTTLHours = 12

type loginResult struct {
	token     string
	name      string
	expiresAt string
	err       error
}

// openBrowserFn is a variable so unit tests can replace it.
var openBrowserFn = openBrowser

func newLoginCmd(opts *cliOptions) *cobra.Command {
	var (
		ttlHours  int
		tokenName string
		noBrowser bool
		rawOutput bool
		timeout   time.Duration
	)

	cmd := &cobra.Command{
		Use:   "login",
		Short: "Authenticate in the browser and print a short-lived API token.",
		Long: "Opens the Strangsible web UI in a browser, waits for the loopback callback " +
			"with a newly minted short-lived token (12h by default), and prints shell " +
			"export statements to stdout (suitable for `eval \"$(strangsible-client login)\"`).",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if ttlHours <= 0 {
				return fmt.Errorf("--ttl-hours must be greater than 0")
			}
			baseURL, err := opts.resolveURL()
			if err != nil {
				return err
			}
			return runBrowserLogin(commandContext(cmd), cmd, baseURL, ttlHours, tokenName, noBrowser, rawOutput, timeout)
		},
	}

	cmd.Flags().IntVar(&ttlHours, "ttl-hours", defaultLoginTTLHours, "Token lifetime in hours")
	cmd.Flags().StringVar(&tokenName, "name", "", "Token name (defaults to cli-<timestamp>)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Print the login URL instead of opening a browser")
	cmd.Flags().BoolVar(&rawOutput, "raw", false, "Print only the raw token to stdout")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum time to wait for browser login")
	return cmd
}

func runBrowserLogin(
	ctx context.Context,
	cmd *cobra.Command,
	baseURL string,
	ttlHours int,
	tokenName string,
	noBrowser bool,
	rawOutput bool,
	timeout time.Duration,
) error {
	state, err := randomState()
	if err != nil {
		return err
	}
	if strings.TrimSpace(tokenName) == "" {
		tokenName = "cli-" + time.Now().UTC().Format("20060102-150405")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen on loopback callback: %w", err)
	}
	defer func() { _ = ln.Close() }()

	callbackURL := fmt.Sprintf("http://%s/callback", ln.Addr().String())
	loginURL := buildCLILoginURL(baseURL, callbackURL, state, ttlHours, tokenName)

	resultCh := make(chan loginResult, 1)
	var once sync.Once
	deliver := func(res loginResult) {
		once.Do(func() { resultCh <- res })
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		gotState := q.Get("state")
		if subtle.ConstantTimeCompare([]byte(gotState), []byte(state)) != 1 {
			http.Error(w, "invalid state parameter", http.StatusBadRequest)
			deliver(loginResult{err: fmt.Errorf("callback state mismatch")})
			return
		}
		if errMsg := q.Get("error"); errMsg != "" {
			http.Error(w, "login failed: "+errMsg, http.StatusBadRequest)
			deliver(loginResult{err: fmt.Errorf("login failed: %s", errMsg)})
			return
		}
		tok := q.Get("token")
		if tok == "" {
			http.Error(w, "missing token parameter", http.StatusBadRequest)
			deliver(loginResult{err: fmt.Errorf("callback did not include a token")})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, callbackSuccessHTML)
		deliver(loginResult{
			token:     tok,
			name:      q.Get("name"),
			expiresAt: q.Get("expires_at"),
		})
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	errOut := cmd.ErrOrStderr()
	if noBrowser {
		fmt.Fprintf(errOut, "Open the following URL in your browser to log in:\n  %s\n", loginURL)
	} else {
		fmt.Fprintf(errOut, "Opening browser for Strangsible login...\nIf it does not open automatically, visit:\n  %s\n", loginURL)
		if err := openBrowserFn(loginURL); err != nil {
			fmt.Fprintf(errOut, "Warning: could not open browser (%v)\n", err)
		}
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	select {
	case res := <-resultCh:
		if res.err != nil {
			return res.err
		}
		if res.name != "" || res.expiresAt != "" {
			fmt.Fprintf(errOut, "Logged in (token %q, expires %s).\n", res.name, res.expiresAt)
		}
		out := cmd.OutOrStdout()
		if rawOutput {
			_, err = fmt.Fprintln(out, res.token)
			return err
		}
		_, err = fmt.Fprintf(out, "export %s=%s\nexport %s=%s\n",
			envURL, shellQuote(baseURL),
			envToken, shellQuote(res.token),
		)
		return err
	case <-waitCtx.Done():
		return fmt.Errorf("timed out waiting for browser login")
	}
}

func buildCLILoginURL(baseURL, callbackURL, state string, ttlHours int, tokenName string) string {
	u, err := url.Parse(strings.TrimRight(baseURL, "/") + "/cli-login")
	if err != nil {
		return baseURL + "/cli-login"
	}
	q := u.Query()
	q.Set("callback", callbackURL)
	q.Set("state", state)
	q.Set("ttl", strconv.Itoa(ttlHours))
	if tokenName != "" {
		q.Set("name", tokenName)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func randomState() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate state: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func openBrowser(targetURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", targetURL) //nolint:gosec // targetURL is a local login URL
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL) //nolint:gosec // targetURL is a local login URL
	default:
		cmd = exec.Command("xdg-open", targetURL) //nolint:gosec // targetURL is a local login URL
	}
	return cmd.Start()
}

const callbackSuccessHTML = `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>Strangsible CLI Login</title></head>
<body style="font-family: system-ui, sans-serif; max-width: 32rem; margin: 4rem auto; padding: 1rem;">
  <h2>Login successful</h2>
  <p>Your Strangsible CLI has received the token. You can close this tab.</p>
</body>
</html>`
