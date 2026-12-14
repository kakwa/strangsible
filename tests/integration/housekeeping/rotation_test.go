package housekeeping_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/housekeeping"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// rotationSetting builds the standard test setting: a random 16-character
// value, a 30-day rotation period, the given coexisting count and max defer.
func rotationSetting(coexisting int, maxDefer time.Duration) store.Setting {
	return store.Setting{
		Type:      "secret",
		Generator: store.Generator{Kind: "random", Length: 16},
		Rotation: store.RotationPolicy{
			Period:     store.Duration(30 * 24 * time.Hour),
			Coexisting: coexisting,
			MaxDefer:   store.Duration(maxDefer),
		},
	}
}

// addRotatableSecret stores a secret and gives it a rotation setting.
func addRotatableSecret(t GinkgoTInterface, st *store.DB, projectID uint64, name, value string, s store.Setting) {
	t.Helper()
	ctx := context.Background()
	Expect(st.AddSecret(ctx, store.SecretRecord{ProjectID: projectID, Name: name, Value: value})).To(Succeed())
	Expect(st.SetSecretSetting(ctx, projectID, name, s)).To(Succeed())
}

// valueOf returns the stored value of a secret.
func valueOf(t GinkgoTInterface, st *store.DB, projectID uint64, name string) string {
	t.Helper()
	rec, err := st.Secret(context.Background(), projectID, name)
	Expect(err).ToNot(HaveOccurred())
	return rec.Value
}

// rotationMetadata returns the parsed __metadata__ companion, requiring its presence.
func rotationMetadata(t GinkgoTInterface, st *store.DB, projectID uint64, name string) *store.SecretMetadata {
	t.Helper()
	md, found, err := st.SecretMetadata(context.Background(), projectID, name)
	Expect(err).ToNot(HaveOccurred())
	Expect(found).To(BeTrue())
	return md
}

// rewriteRotationMetadata mutates a secret's __metadata__ companion in place.
// Tests use it to backdate schedule and deferral timestamps beyond what the
// store would reach on its own.
func rewriteRotationMetadata(t GinkgoTInterface, st *store.DB, conn *sql.DB, projectID uint64, name string, mutate func(*store.SecretMetadata)) {
	t.Helper()
	ctx := context.Background()
	md, found, err := st.SecretMetadata(ctx, projectID, name)
	Expect(err).ToNot(HaveOccurred())
	Expect(found).To(BeTrue())
	mutate(md)
	encoded, err := json.Marshal(md)
	Expect(err).ToNot(HaveOccurred())
	_, err = conn.ExecContext(ctx,
		"UPDATE secrets SET value = $1 WHERE project_id = $2 AND name = $3",
		string(encoded), projectID, store.MetadataName(name))
	Expect(err).ToNot(HaveOccurred())
}

// openRotationDB opens a private PostgreSQL database for one test and a raw
// handle for backdating companions. Tests skip when no DSN is configured.
func openRotationDB(t GinkgoTInterface, label string) (*store.DB, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	dsn := testutil.TestDSN(t, label)
	st, err := store.Open(ctx, dsn)
	Expect(err).ToNot(HaveOccurred())
	return st, testutil.SQLDB(t, dsn)
}

// rotationProjectIDs syncs the given project names (SyncProjects replaces the
// whole project set, so every project must be listed in one call) and returns
// their IDs.
func rotationProjectIDs(t GinkgoTInterface, st *store.DB, names ...string) []uint64 {
	t.Helper()
	ctx := context.Background()
	projects := make([]cfg.ProjectConfig, 0, len(names))
	for _, n := range names {
		projects = append(projects, cfg.ProjectConfig{Name: n, Path: "/tmp/" + n})
	}
	Expect(st.SyncProjects(ctx, projects)).To(Succeed())
	ids := make([]uint64, 0, len(names))
	for _, n := range names {
		id, err := st.ProjectID(ctx, n)
		Expect(err).ToNot(HaveOccurred())
		ids = append(ids, id)
	}
	return ids
}

var _ = Describe("Rotation", func() {
	// TestRotationPass exercises the whole automatic pass: a due secret is
	// rotated, a due secret whose previous version is still in use defers,
	// a deferral past max_defer is forced (evicting the in-use version), and
	// a quiet secret raises the silence alert while a never-read one does not.
	It("rotates due secrets, reports deferrals, and flags silent secrets", func() {
		ctx := context.Background()
		st, conn := openRotationDB(GinkgoT(), "rotation")
		defer st.Close()
		ids := rotationProjectIDs(GinkgoT(), st, "home", "edge")
		home, edge := ids[0], ids[1]

		// A: due with a single version, so it rotates cleanly.
		addRotatableSecret(GinkgoT(), st, home, "db_password", "v0", rotationSetting(2, 7*24*time.Hour))
		rewriteRotationMetadata(GinkgoT(), st, conn, home, "db_password", func(md *store.SecretMetadata) {
			past := time.Now().UTC().Add(-time.Hour)
			md.NextRotation = &past
		})

		// B: due, but the previous version is ticked inside the recent-use
		// window and the deferral is young, so it defers.
		addRotatableSecret(GinkgoT(), st, home, "api_key", "v0", rotationSetting(2, 7*24*time.Hour))
		resB, err := st.RotateSecret(ctx, home, "api_key", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		prevB := rotationMetadata(GinkgoT(), st, home, "api_key").Versions[1].UUID
		_, err = st.Tick(ctx, prevB, "worker")
		Expect(err).ToNot(HaveOccurred())
		rewriteRotationMetadata(GinkgoT(), st, conn, home, "api_key", func(md *store.SecretMetadata) {
			past := time.Now().UTC().Add(-time.Hour)
			md.NextRotation = &past
			since := time.Now().UTC().Add(-30 * time.Minute)
			md.DeferredSince = &since
		})

		// C: due and deferred past max_defer, so the pass forces it and
		// evicts the in-use version.
		addRotatableSecret(GinkgoT(), st, home, "legacy", "v0", rotationSetting(2, 24*time.Hour))
		resC, err := st.RotateSecret(ctx, home, "legacy", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		prevC := rotationMetadata(GinkgoT(), st, home, "legacy").Versions[1].UUID
		_, err = st.Tick(ctx, prevC, "worker")
		Expect(err).ToNot(HaveOccurred())
		rewriteRotationMetadata(GinkgoT(), st, conn, home, "legacy", func(md *store.SecretMetadata) {
			past := time.Now().UTC().Add(-time.Hour)
			md.NextRotation = &past
			old := time.Now().UTC().Add(-48 * time.Hour)
			md.DeferredSince = &old
		})

		// D: read long ago, beyond its own silence window.
		dSet := rotationSetting(2, 7*24*time.Hour)
		dSet.Rotation.Silence = store.Duration(24 * time.Hour)
		addRotatableSecret(GinkgoT(), st, edge, "quiet", "v0", dSet)
		_, _, err = st.ReadSecret(ctx, edge, "quiet")
		Expect(err).ToNot(HaveOccurred())
		rewriteRotationMetadata(GinkgoT(), st, conn, edge, "quiet", func(md *store.SecretMetadata) {
			old := time.Now().UTC().Add(-48 * time.Hour)
			md.LastRead = old
		})

		// E: versioned but never read: no usage baseline, never flagged.
		addRotatableSecret(GinkgoT(), st, home, "fresh", "v0", rotationSetting(2, 7*24*time.Hour))

		core, logs := observer.New(zap.DebugLevel)
		task := housekeeping.NewRotation(st, zap.New(core))
		Expect(task).NotTo(BeNil())
		task.Once(ctx)

		byEvent := map[string][]observer.LoggedEntry{}
		for _, e := range logs.All() {
			byEvent[e.ContextMap()["event"].(string)] = append(byEvent[e.ContextMap()["event"].(string)], e)
		}

		// A and C rotated; C reports the evicted version.
		rotated := map[string]observer.LoggedEntry{}
		for _, e := range byEvent["secret.rotated"] {
			rotated[e.ContextMap()["secret"].(string)] = e
		}
		Expect(rotated).To(HaveLen(2))
		Expect(rotated["db_password"].ContextMap()["project"]).To(Equal("home"))
		Expect(rotated["legacy"].ContextMap()["project"]).To(Equal("home"))
		Expect(rotated["legacy"].ContextMap()["evicted"]).To(Equal(prevC))

		// A's value changed and it was rescheduled out of the due set.
		Expect(valueOf(GinkgoT(), st, home, "db_password")).NotTo(Equal("v0"))
		mdA := rotationMetadata(GinkgoT(), st, home, "db_password")
		Expect(mdA.NextRotation).NotTo(BeNil())
		Expect(*mdA.NextRotation).To(BeTemporally(">", time.Now().UTC().Add(29*24*time.Hour)))

		// B deferred: the value is untouched and the marker survived the pass.
		deferred := byEvent["rotation.deferred"]
		Expect(deferred).To(HaveLen(1))
		Expect(deferred[0].ContextMap()["project"]).To(Equal("home"))
		Expect(deferred[0].ContextMap()["secret"]).To(Equal("api_key"))
		d, err := time.ParseDuration(deferred[0].ContextMap()["deferred"].(string))
		Expect(err).ToNot(HaveOccurred())
		Expect(d).To(BeNumerically("~", 30*time.Minute, time.Minute))
		Expect(valueOf(GinkgoT(), st, home, "api_key")).To(Equal(resB.Value))
		mdB := rotationMetadata(GinkgoT(), st, home, "api_key")
		Expect(mdB.DeferredSince).NotTo(BeNil())

		// C was forced: the in-use version was evicted and the marker cleared.
		forced := byEvent["rotation.forced"]
		Expect(forced).To(HaveLen(1))
		Expect(forced[0].ContextMap()["secret"]).To(Equal("legacy"))
		Expect(forced[0].ContextMap()["evicted"]).To(Equal(prevC))
		Expect(valueOf(GinkgoT(), st, home, "legacy")).NotTo(Equal(resC.Value))
		mdC := rotationMetadata(GinkgoT(), st, home, "legacy")
		Expect(mdC.DeferredSince).To(BeNil())

		// D is flagged quiet; E has no baseline and is not.
		silence := byEvent["secret.silent"]
		Expect(silence).To(HaveLen(1))
		Expect(silence[0].ContextMap()["project"]).To(Equal("edge"))
		Expect(silence[0].ContextMap()["secret"]).To(Equal("quiet"))
		Expect(silence[0].ContextMap()["quiet_for"]).To(Equal((24 * time.Hour).String()))
	})

	It("never flags a secret whose setting carries no silence window", func() {
		ctx := context.Background()
		st, conn := openRotationDB(GinkgoT(), "rotation-nosilence")
		defer st.Close()
		home := rotationProjectIDs(GinkgoT(), st, "home")[0]

		// Read long ago, but the rotation setting has no silence window, so
		// the secret is never reported as silent.
		addRotatableSecret(GinkgoT(), st, home, "quiet", "v0", rotationSetting(2, 7*24*time.Hour))
		_, _, err := st.ReadSecret(ctx, home, "quiet")
		Expect(err).ToNot(HaveOccurred())
		rewriteRotationMetadata(GinkgoT(), st, conn, home, "quiet", func(md *store.SecretMetadata) {
			old := time.Now().UTC().Add(-48 * time.Hour)
			md.LastRead = old
		})

		core, logs := observer.New(zap.DebugLevel)
		task := housekeeping.NewRotation(st, zap.New(core))
		Expect(task).NotTo(BeNil())
		task.Once(ctx)

		for _, e := range logs.All() {
			Expect(e.ContextMap()["event"]).NotTo(Equal("secret.silent"))
		}
	})
})
