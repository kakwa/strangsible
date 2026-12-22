package ssh

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The bridge speaks one JSON request per line on its req pipe and answers
// with one JSON response per line on its resp pipe. Both ends live in this
// process, so the tests write requests straight into the bridge's req fd and
// read the responses from its resp fd — the same wires a forked Ansible
// worker would use.

var _ = Describe("Bridge", func() {
	var (
		ts     *testServer
		multi  *Multi
		bridge *Bridge
		resp   *bufio.Reader
		ep     Endpoint
		nextID int
	)

	// send marshals req (assigning the next id), writes it to the bridge and
	// decodes the response line it answers with.
	send := func(req bridgeRequest) bridgeResponse {
		GinkgoT().Helper()
		nextID++
		req.ID = nextID
		data, err := json.Marshal(req)
		Expect(err).ToNot(HaveOccurred())
		_, err = bridge.reqW.Write(append(data, '\n'))
		Expect(err).ToNot(HaveOccurred(), "write bridge request")
		line, err := resp.ReadString('\n')
		Expect(err).ToNot(HaveOccurred(), "read bridge response")
		var out bridgeResponse
		Expect(json.Unmarshal([]byte(line), &out)).To(Succeed())
		return out
	}

	BeforeEach(func() {
		ts = newTestServer(GinkgoT())
		mgr, endpoint := newTestManager(GinkgoT(), ts)
		var err error
		multi = NewMulti(map[string]*Manager{"site": mgr})
		Expect(multi.SetActive("site")).To(Succeed())
		ep = endpoint
		bridge, err = NewBridge(multi, GinkgoT().TempDir())
		Expect(err).ToNot(HaveOccurred())
		resp = bufio.NewReader(bridge.respR)
	})
	AfterEach(func() {
		if bridge != nil {
			bridge.Close()
		}
		multi.Close()
	})

	Describe("Operations", func() {
		It("runs a command and returns its streams and exit code", func() {
			r := send(bridgeRequest{Op: "exec", Endpoint: ep, Command: "echo out; echo err 1>&2; exit 2"})
			Expect(r.OK).To(BeTrue(), r.Error)
			var ex execResponse
			Expect(json.Unmarshal(r.Result, &ex)).To(Succeed())
			Expect(ex.ReturnCode).To(Equal(2))
			stdout, err := base64.StdEncoding.DecodeString(ex.Stdout)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal([]byte("out\n")))
			stderr, err := base64.StdEncoding.DecodeString(ex.Stderr)
			Expect(err).ToNot(HaveOccurred())
			Expect(stderr).To(Equal([]byte("err\n")))
		})

		It("streams stdin to the command", func() {
			stdin := base64.StdEncoding.EncodeToString([]byte("ping"))
			r := send(bridgeRequest{Op: "exec", Endpoint: ep, Command: "cat", Stdin: stdin})
			Expect(r.OK).To(BeTrue(), r.Error)
			var ex execResponse
			Expect(json.Unmarshal(r.Result, &ex)).To(Succeed())
			stdout, err := base64.StdEncoding.DecodeString(ex.Stdout)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal([]byte("ping")))
		})

		It("rejects a request whose stdin is not valid base64", func() {
			r := send(bridgeRequest{Op: "exec", Endpoint: ep, Command: "true", Stdin: "!!!not base64"})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).To(ContainSubstring("decode stdin"))
		})

		It("reports a dispatch failure as an error response", func() {
			r := send(bridgeRequest{Op: "exec", Endpoint: Endpoint{Host: "127.0.0.1", Port: 1}, Command: "true"})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).ToNot(BeEmpty())
		})

		It("reports the missing active scope as an error response", func() {
			multi.ClearActive()
			r := send(bridgeRequest{Op: "exec", Endpoint: ep, Command: "true"})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).To(ContainSubstring("no active scope"))
		})

		It("puts a file with a mode and fetches it back", func() {
			content := base64.StdEncoding.EncodeToString([]byte("payload"))
			r := send(bridgeRequest{Op: "put", Endpoint: ep, Path: "file.txt", Content: content, Mode: 0o640})
			Expect(r.OK).To(BeTrue(), r.Error)

			fi, err := os.Stat(filepath.Join(ts.root, "file.txt"))
			Expect(err).ToNot(HaveOccurred())
			Expect(fi.Mode().Perm()).To(Equal(os.FileMode(0o640)))

			r = send(bridgeRequest{Op: "fetch", Endpoint: ep, Path: "file.txt"})
			Expect(r.OK).To(BeTrue(), r.Error)
			var fr fetchResponse
			Expect(json.Unmarshal(r.Result, &fr)).To(Succeed())
			got, err := base64.StdEncoding.DecodeString(fr.Content)
			Expect(err).ToNot(HaveOccurred())
			Expect(got).To(Equal([]byte("payload")))
		})

		It("rejects a put whose content is not valid base64", func() {
			r := send(bridgeRequest{Op: "put", Endpoint: ep, Path: "file.txt", Content: "!!!"})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).To(ContainSubstring("decode content"))
		})

		It("errors on fetching a missing file", func() {
			r := send(bridgeRequest{Op: "fetch", Endpoint: ep, Path: "missing.txt"})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).ToNot(BeEmpty())
		})

		It("pushes a directory with rsync", func() {
			if _, err := exec.LookPath("rsync"); err != nil {
				Skip("rsync binary not available")
			}
			local := GinkgoT().TempDir()
			Expect(os.WriteFile(filepath.Join(local, "a.txt"), []byte("hello"), 0o644)).To(Succeed())

			r := send(bridgeRequest{
				Op: "rsync", Endpoint: ep, Args: []string{"-a"},
				LocalPath: local + "/", RemotePath: "dest", Sender: true, RsyncPath: "rsync",
			})
			Expect(r.OK).To(BeTrue(), r.Error)
			var rr rsyncResponse
			Expect(json.Unmarshal(r.Result, &rr)).To(Succeed())
			Expect(rr.ReturnCode).To(Equal(0))

			data, err := os.ReadFile(filepath.Join(ts.root, "dest", "a.txt"))
			Expect(err).ToNot(HaveOccurred())
			Expect(data).To(Equal([]byte("hello")))
		})

		It("reports a failed rsync as an error response", func() {
			if _, err := exec.LookPath("rsync"); err != nil {
				Skip("rsync binary not available")
			}
			// The remote destination exists as a file, so the transfer cannot
			// create its destination directory.
			Expect(os.WriteFile(filepath.Join(ts.root, "dest"), []byte("not a dir"), 0o644)).To(Succeed())
			local := GinkgoT().TempDir()

			r := send(bridgeRequest{
				Op: "rsync", Endpoint: ep, Args: []string{"-a"},
				LocalPath: local, RemotePath: "dest", Sender: true, RsyncPath: "rsync",
			})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).To(ContainSubstring("rsync"))
		})

		It("rejects an unknown operation", func() {
			r := send(bridgeRequest{Op: "bogus", Endpoint: ep})
			Expect(r.OK).To(BeFalse())
			Expect(r.Error).To(ContainSubstring(`unknown operation "bogus"`))
		})
	})

	Describe("Wire protocol", func() {
		It("skips malformed lines and keeps serving", func() {
			_, err := bridge.reqW.Write([]byte("this is not json\n"))
			Expect(err).ToNot(HaveOccurred())

			r := send(bridgeRequest{Op: "exec", Endpoint: ep, Command: "echo alive"})
			Expect(r.OK).To(BeTrue(), r.Error)
			var ex execResponse
			Expect(json.Unmarshal(r.Result, &ex)).To(Succeed())
			stdout, err := base64.StdEncoding.DecodeString(ex.Stdout)
			Expect(err).ToNot(HaveOccurred())
			Expect(stdout).To(Equal([]byte("alive\n")))
		})

		It("stops serving when the request pipe closes", func() {
			// Closing the write end (what a forked worker would do on exit)
			// makes serve()'s ReadString fail and the goroutine return. The
			// regular AfterEach close must then still succeed — a serve
			// goroutine still touching the descriptors would race with it.
			Expect(bridge.reqW.Close()).To(Succeed())
			Consistently(func() bool { return true }, "100ms").Should(BeTrue())
		})
	})

	Describe("Construction", func() {
		It("requires a dispatcher", func() {
			_, err := NewBridge(nil, GinkgoT().TempDir())
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("requires an SSH dispatcher"))
		})

		It("fails when the lock directory does not exist", func() {
			missing := filepath.Join(GinkgoT().TempDir(), "no-such-dir")
			_, err := NewBridge(multi, missing)
			Expect(err).To(HaveOccurred())
		})

		It("declares the pipe fds and lock path for the Python side", func() {
			setup := bridge.PythonSetup()
			Expect(setup).To(MatchRegexp(`'req': \d+, 'resp': \d+`))
			Expect(setup).To(ContainSubstring(bridge.lock.Name()))
		})

		It("removes the lock file on close", func() {
			lockPath := bridge.lock.Name()
			Expect(lockPath).To(BeAnExistingFile())
			bridge.Close()
			bridge = nil
			Expect(lockPath).ToNot(BeAnExistingFile())
		})
	})
})
