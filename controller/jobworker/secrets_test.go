package jobworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	store "github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/redact"
	"go.uber.org/zap"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// fakeProvider serves a fixed set of secrets; it stands in for the store so
// the resolution and redaction logic can be tested without a database. A name
// in errs always fails with that error; a name in neither map is not found.
type fakeProvider struct {
	secrets map[string]string
	errs    map[string]error
}

func (f *fakeProvider) Secret(_ context.Context, _, name string) (string, error) {
	if err := f.errs[name]; err != nil {
		return "", err
	}
	if v, ok := f.secrets[name]; ok {
		return v, nil
	}
	return "", store.ErrNotFound
}

var _ = Describe("parseSecretValue", func() {
	tests := []struct {
		name string
		raw  string
		want any
	}{
		{name: "plain string", raw: "hunter2", want: "hunter2"},
		{name: "json scalar number", raw: "42", want: "42"},
		{name: "json scalar string", raw: `"quoted"`, want: `"quoted"`},
		{name: "json scalar bool", raw: "true", want: "true"},
		{name: "json object", raw: `{"user":"a","pass":"b"}`, want: map[string]any{"user": "a", "pass": "b"}},
		{name: "json array", raw: `["a","b"]`, want: []any{"a", "b"}},
		{name: "nested json", raw: `{"a":{"b":"c"}}`, want: map[string]any{"a": map[string]any{"b": "c"}}},
		{name: "invalid json", raw: "{not json", want: "{not json"},
		{name: "empty string", raw: "", want: ""},
	}
	for _, tt := range tests {
		It(tt.name, func() {
			got := parseSecretValue(tt.raw)
			Expect(got).To(Equal(tt.want))
		})
	}
})

var _ = Describe("scrubValues", func() {
	tests := []struct {
		name string
		raws []string
		want []string
	}{
		{
			name: "plain values whole",
			raws: []string{"alpha", "beta"},
			want: []string{"alpha", "beta"},
		},
		{
			name: "structured value adds string leaves",
			raws: []string{`{"user":"bob","pass":"s3cr3t"}`},
			// The raw value and every string leaf are redacted.
			want: []string{`{"user":"bob","pass":"s3cr3t"}`, "bob", "s3cr3t"},
		},
		{
			name: "dedupes repeated values",
			raws: []string{"same", "same", `{"x":"same"}`},
			want: []string{"same", `{"x":"same"}`},
		},
		{
			name: "empty value contributes nothing",
			raws: []string{""},
			want: []string{},
		},
		{
			name: "scalar json adds no extra leaves",
			raws: []string{"42"},
			want: []string{"42"},
		},
	}
	for _, tt := range tests {
		It(tt.name, func() {
			got := scrubValues(tt.raws)
			// Order-insensitive set equality: every want element appears in got
			// and nothing else does.
			Expect(got).To(HaveLen(len(tt.want)))
			for _, w := range tt.want {
				Expect(got).To(ContainElement(w))
			}
		})
	}
})

var _ = Describe("redact", func() {
	It("masks a secret in a string", func() {
		Expect(redactString(redact.New("hunter2"), "the password is hunter2 here")).To(Equal("the password is ****** here"))
	})

	It("leaves the string unchanged without a redactor", func() {
		Expect(redactString(nil, "clean")).To(Equal("clean"))
	})

	It("masks repeated occurrences", func() {
		Expect(redactString(redact.New("a"), "a b a")).To(Equal("****** b ******"))
	})
})

// resultFixture builds a Result with a secret in every scrubbed field.
func resultFixture() *ansible_playbook_wrapper.Result {
	return &ansible_playbook_wrapper.Result{
		DisplayTail: "tail with s3cr3t",
		Errors:      []store.PlaybookLog{{Event: "error", Message: "error mentions s3cr3t"}},
		Tasks: []ansible_playbook_wrapper.TaskResult{
			{Task: "t", Host: "h", Status: "changed", Diff: "before: s3cr3t\nafter: bob", Error: "task failed on s3cr3t"},
		},
		Facts: map[string]json.RawMessage{"host": json.RawMessage(`{"user":"bob"}`)},
	}
}

var _ = Describe("redactResult", func() {
	It("masks secret material out of every displayable field", func() {
		result := resultFixture()
		redactResult(result, redact.New("s3cr3t", "bob"))

		Expect(result.DisplayTail).To(Equal("tail with ******"))
		Expect(result.Errors[0].Message).To(Equal("error mentions ******"))
		Expect(result.Tasks[0].Diff).To(Equal("before: ******\nafter: ******"))
		Expect(result.Tasks[0].Error).To(Equal("task failed on ******"))
		Expect(string(result.Facts["host"])).To(Equal(`{"user":"******"}`))
	})

	It("is a no-op without secrets", func() {
		before := resultFixture()
		after := *before
		redactResult(&after, nil)
		Expect(after).To(Equal(*before))
	})
})

var _ = Describe("injectSecrets", func() {
	It("writes the resolved secrets to a private file and builds the redactor", func() {
		provider := &fakeProvider{secrets: map[string]string{
			"plain": "hunter2",
			"json":  `{"user":"bob","pass":"s3cr3t"}`,
			// Rotated before: its old values must be masked as well.
			store.OldValuesName("plain"): `["old1","old2"]`,
		}}
		s := NewServer(nil, nil, provider, GinkgoT().TempDir(), zap.NewNop())

		args, anon, cleanup, err := s.injectSecrets(RunArgs{
			Project: "home",
			Args:    []string{"-m", "debug"},
			Secrets: []string{"plain", "json"},
		})
		Expect(err).ToNot(HaveOccurred())
		defer cleanup()

		// The original args are preserved and --extra-vars @file is appended last.
		Expect(args).To(HaveLen(4))
		Expect(args[0:3]).To(Equal([]string{"-m", "debug", "--extra-vars"}))
		filePath := strings.TrimPrefix(args[3], "@")
		data, err := os.ReadFile(filePath)
		Expect(err).ToNot(HaveOccurred())
		var decoded map[string]any
		Expect(json.Unmarshal(data, &decoded)).To(Succeed())
		secretDict, ok := decoded["strangsible_secrets"].(map[string]any)
		Expect(ok).To(BeTrue(), fmt.Sprintf("secrets file missing strangsible_secrets dict: %s", data))
		Expect(secretDict["plain"]).To(Equal("hunter2"))
		_, ok = secretDict["json"].(map[string]any)
		Expect(ok).To(BeTrue(), fmt.Sprintf("strangsible_secrets.json is not a structured dict: %v", secretDict["json"]))

		// The anonymizer covers each raw value, every string leaf of structured
		// values, and the old values of rotated secrets.
		want := []string{
			"hunter2", `{"user":"bob","pass":"s3cr3t"}`, "bob", "s3cr3t",
			`["old1","old2"]`, "old1", "old2",
		}
		got := anon.Values()
		for _, w := range want {
			Expect(got).To(ContainElement(w))
		}

		// Cleanup removes the private file.
		cleanup()
		_, err = os.Stat(filePath)
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	It("leaves the args unchanged when no secrets are declared", func() {
		s := NewServer(nil, nil, nil, GinkgoT().TempDir(), zap.NewNop())
		args, anon, _, err := s.injectSecrets(RunArgs{Args: []string{"-m", "debug"}})
		Expect(err).ToNot(HaveOccurred())
		Expect(args).To(Equal([]string{"-m", "debug"}))
		Expect(anon.HasSecrets()).To(BeFalse())
	})

	It("masks the old values of rotated secrets", func() {
		// Spec example: db_password was rotated from oldpwd to new_password. The
		// old value is no longer the current secret, but the run output (a diff of
		// the changed file) must mask both sides.
		provider := &fakeProvider{secrets: map[string]string{
			"db_password":                      "new_password",
			store.OldValuesName("db_password"): `["oldpwd"]`,
		}}
		s := NewServer(nil, nil, provider, GinkgoT().TempDir(), zap.NewNop())

		_, anon, cleanup, err := s.injectSecrets(RunArgs{
			Project: "home",
			Args:    []string{"-m", "debug"},
			Secrets: []string{"db_password"},
		})
		Expect(err).ToNot(HaveOccurred())
		defer cleanup()

		diff := `-db_password: "oldpwd"
+db_password: "new_password"`
		want := `-db_password: "******"
+db_password: "******"`
		Expect(anon.Anonymize(diff)).To(Equal(want))
	})

	It("fails when a declared secret is missing", func() {
		provider := &fakeProvider{secrets: map[string]string{"present": "x"}}
		s := NewServer(nil, nil, provider, GinkgoT().TempDir(), zap.NewNop())
		_, _, cleanup, err := s.injectSecrets(RunArgs{Project: "home", Secrets: []string{"present", "absent"}})
		defer cleanup()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("absent"))
	})

	It("fails when the worker has no store", func() {
		s := NewServer(nil, nil, nil, GinkgoT().TempDir(), zap.NewNop())
		_, _, _, err := s.injectSecrets(RunArgs{Project: "home", Secrets: []string{"a"}})
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("resolveSecrets", func() {
	It("resolves values, reports missing names, and counts duplicates once", func() {
		provider := &fakeProvider{secrets: map[string]string{"a": "1", "b": "2"}}

		values, missing, err := resolveSecrets(context.Background(), provider, "proj", []string{"a", "b", "c", "a"})
		Expect(err).ToNot(HaveOccurred())
		Expect(missing).To(ConsistOf("c"))
		Expect(values).To(HaveLen(2))
		Expect(values).To(HaveKeyWithValue("a", "1"))
		Expect(values).To(HaveKeyWithValue("b", "2"))

		// No declared secrets: nothing resolved, nothing missing.
		values, missing, err = resolveSecrets(context.Background(), provider, "proj", nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(values).To(BeEmpty())
		Expect(missing).To(BeEmpty())
	})

	It("fails immediately on a non-not-found error", func() {
		// A non-not-found failure (a vault read error, a missing vault client)
		// fails the resolution immediately with the wrapped error.
		boom := errors.New("vault unavailable")
		provider := &fakeProvider{errs: map[string]error{"bad": boom}}
		values, missing, err := resolveSecrets(context.Background(), provider, "proj", []string{"bad"})
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, boom)).To(BeTrue())
		Expect(values).To(BeNil())
		Expect(missing).To(BeEmpty())
	})
})

var _ = Describe("oldValues", func() {
	It("returns only the stored old-value companions", func() {
		provider := &fakeProvider{
			secrets: map[string]string{
				"plain": "hunter2",
				// Rotated before: its old values must be returned.
				store.OldValuesName("plain"): `["old1"]`,
			},
			errs: map[string]error{
				// A vault-type secret never has an old-values companion, and the
				// lookup must not fail the run for it.
				store.OldValuesName("vaulted"): store.ErrNotFound,
			},
		}
		s := NewServer(nil, nil, provider, GinkgoT().TempDir(), zap.NewNop())

		old := s.oldValues(context.Background(), "home", map[string]string{"plain": "hunter2", "vaulted": "v"})
		Expect(old).To(ConsistOf(`["old1"]`))
	})
})
