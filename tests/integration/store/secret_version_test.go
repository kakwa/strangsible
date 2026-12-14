package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// versionSetting builds the standard test setting: a random 16-character
// value, a 30-day rotation period, the given coexisting count and max defer.
func versionSetting(coexisting int, maxDefer time.Duration) store.Setting {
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

// addVersionedSecret stores a secret and gives it a rotation setting.
func addVersionedSecret(t GinkgoTInterface, d *store.DB, projectID uint64, name, value string, s store.Setting) {
	t.Helper()
	ctx := context.Background()
	Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: projectID, Name: name, Value: value})).To(Succeed())
	Expect(d.SetSecretSetting(ctx, projectID, name, s)).To(Succeed())
}

// secretValue returns the stored value of a secret.
func secretValue(t GinkgoTInterface, d *store.DB, projectID uint64, name string) string {
	t.Helper()
	rec, err := d.Secret(context.Background(), projectID, name)
	Expect(err).ToNot(HaveOccurred())
	return rec.Value
}

// oldValuesOf returns the parsed __old_values__ companion of a secret, or an
// empty list when the companion does not exist.
func oldValuesOf(t GinkgoTInterface, d *store.DB, projectID uint64, name string) []store.OldValue {
	t.Helper()
	rec, err := d.Secret(context.Background(), projectID, store.OldValuesName(name))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return []store.OldValue{}
		}
		Expect(err).ToNot(HaveOccurred())
	}
	var values []store.OldValue
	Expect(json.Unmarshal([]byte(rec.Value), &values)).To(Succeed())
	return values
}

// metadataOf returns the parsed __metadata__ companion, requiring its presence.
func metadataOf(t GinkgoTInterface, d *store.DB, projectID uint64, name string) *store.SecretMetadata {
	t.Helper()
	md, found, err := d.SecretMetadata(context.Background(), projectID, name)
	Expect(err).ToNot(HaveOccurred())
	Expect(found).To(BeTrue())
	return md
}

// rewriteMetadata mutates a secret's __metadata__ companion in place. Tests
// use it to backdate schedule and deferral timestamps beyond what the store
// would reach on its own.
func rewriteMetadata(t GinkgoTInterface, d *store.DB, conn *sql.DB, projectID uint64, name string, mutate func(*store.SecretMetadata)) {
	t.Helper()
	ctx := context.Background()
	md, found, err := d.SecretMetadata(ctx, projectID, name)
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

var _ = Describe("Secret versioning", func() {
	// TestSecretVersionLifecycle walks the rotation lifecycle: seeding, rotation
	// shifting the old version to previous, coexisting eviction, and the ticker
	// statuses as a version ages from current to previous to retired.
	It("walks the rotation lifecycle from current to previous to retired", func() {
		ctx := context.Background()
		d, dsn := openTestDB(GinkgoT())
		defer d.Close()
		conn := testutil.SQLDB(GinkgoT(), dsn)
		home := seedProject(GinkgoT(), d, "home")

		addVersionedSecret(GinkgoT(), d, home, "db_password", "v0", versionSetting(3, 7*24*time.Hour))

		// Seeding: one current version, a scheduled next rotation.
		md := metadataOf(GinkgoT(), d, home, "db_password")
		Expect(md.Versions).To(HaveLen(1))
		Expect(md.Current).To(Equal(md.Versions[0].UUID))
		Expect(md.Versions[0].Status).To(Equal(store.VersionCurrent))
		Expect(md.Created).ToNot(BeZero())
		Expect(md.Updated).ToNot(BeZero())
		Expect(md.NextRotation).ToNot(BeNil())
		Expect(time.Until(*md.NextRotation)).To(BeNumerically(">", 29*24*time.Hour))

		// ReadSecret returns the value with the current version UUID.
		value, readUUID, err := d.ReadSecret(ctx, home, "db_password")
		Expect(err).ToNot(HaveOccurred())
		Expect(value).To(Equal("v0"))
		Expect(readUUID).To(Equal(md.Current))

		// First rotation: new value and UUID, old version becomes previous, no
		// eviction yet (coexisting 3).
		uuid0 := md.Current
		res, err := d.RotateSecret(ctx, home, "db_password", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res.Status).To(Equal(store.RotateApplied))
		Expect(res.Forced).To(BeFalse())
		Expect(res.Evicted).To(BeEmpty())
		Expect(res.Value).ToNot(Equal("v0"))
		Expect(res.UUID).ToNot(Equal(uuid0))
		Expect(secretValue(GinkgoT(), d, home, "db_password")).To(Equal(res.Value))
		md = metadataOf(GinkgoT(), d, home, "db_password")
		Expect(md.Versions).To(HaveLen(2))
		Expect(md.Current).To(Equal(res.UUID))
		Expect(md.Versions[0].Status).To(Equal(store.VersionCurrent))
		Expect(md.Versions[1].UUID).To(Equal(uuid0))
		Expect(md.Versions[1].Status).To(Equal(store.VersionPrevious))
		got := oldValuesOf(GinkgoT(), d, home, "db_password")
		Expect(got).To(HaveLen(1))
		Expect(got[0].UUID).To(Equal(uuid0))
		Expect(got[0].Value).To(Equal("v0"))

		// Ticker: current version ticks current; the previous one ticks previous
		// and is reported stale.
		tr, err := d.Tick(ctx, res.UUID, "worker-1")
		Expect(err).ToNot(HaveOccurred())
		Expect(tr.Status).To(Equal(store.TickCurrent))
		Expect(tr.Current).To(Equal(res.UUID))
		tr, err = d.Tick(ctx, uuid0, "worker-1")
		Expect(err).ToNot(HaveOccurred())
		Expect(tr.Status).To(Equal(store.TickPrevious))
		Expect(tr.Stale).To(BeTrue())
		Expect(tr.Current).To(Equal(res.UUID))

		// Second rotation keeps both previous versions.
		res2, err := d.RotateSecret(ctx, home, "db_password", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res2.Evicted).To(BeEmpty())
		md = metadataOf(GinkgoT(), d, home, "db_password")
		Expect(md.Versions).To(HaveLen(3))
		Expect(md.Current).To(Equal(res2.UUID))
		got = oldValuesOf(GinkgoT(), d, home, "db_password")
		Expect(got).To(HaveLen(2))
		Expect(got[0].UUID).To(Equal(res.UUID))
		Expect(got[0].Value).To(Equal(res.Value))
		Expect(got[1].UUID).To(Equal(uuid0))
		Expect(got[1].Value).To(Equal("v0"))

		// Third rotation evicts the oldest version (v0). Age v0 out of the
		// "last hour" window first, so the rotation evicts it instead of
		// deferring on a recently used version.
		rewriteMetadata(GinkgoT(), d, conn, home, "db_password", func(md *store.SecretMetadata) {
			old := time.Now().UTC().Add(-2 * time.Hour)
			if md.Versions[2].Clients == nil {
				md.Versions[2].Clients = map[string]time.Time{}
			}
			md.Versions[2].LastUsed = old
			md.Versions[2].Clients["worker-1"] = old
		})
		res3, err := d.RotateSecret(ctx, home, "db_password", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res3.Evicted).To(Equal(uuid0))
		md = metadataOf(GinkgoT(), d, home, "db_password")
		Expect(md.Versions).To(HaveLen(3))
		Expect(md.Current).To(Equal(res3.UUID))
		got = oldValuesOf(GinkgoT(), d, home, "db_password")
		Expect(got).To(HaveLen(2))
		Expect(got[0].UUID).To(Equal(res2.UUID))
		Expect(got[0].Value).To(Equal(res2.Value))
		Expect(got[1].UUID).To(Equal(res.UUID))
		Expect(got[1].Value).To(Equal(res.Value))

		// The evicted version stays resolvable by the index and ticks retired.
		pid, name, err := d.VersionOf(ctx, uuid0)
		Expect(err).ToNot(HaveOccurred())
		Expect(pid).To(Equal(home))
		Expect(name).To(Equal("db_password"))
		tr, err = d.Tick(ctx, uuid0, "worker-1")
		Expect(err).ToNot(HaveOccurred())
		Expect(tr.Status).To(Equal(store.TickRetired))
		Expect(tr.Current).To(Equal(res3.UUID))

		// Companion records are store internals: never listed.
		list, err := d.ListSecrets(ctx, home)
		Expect(err).ToNot(HaveOccurred())
		for _, s := range list {
			Expect(s.Name).ToNot(HavePrefix("__"))
		}
	})

	// TestSecretRotationDeferAndForce checks the defer gate: a rotation that would
	// evict a version ticked within the last hour defers (recording deferred_since),
	// and a deferral older than max_defer forces the rotation.
	It("defers a rotation that would evict a recently used version and forces it past max defer", func() {
		ctx := context.Background()
		d, dsn := openTestDB(GinkgoT())
		defer d.Close()
		conn := testutil.SQLDB(GinkgoT(), dsn)
		home := seedProject(GinkgoT(), d, "home")

		addVersionedSecret(GinkgoT(), d, home, "api_key", "v0", versionSetting(2, 7*24*time.Hour))

		res, err := d.RotateSecret(ctx, home, "api_key", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		uuid0 := metadataOf(GinkgoT(), d, home, "api_key").Versions[1].UUID

		// Tick the previous version so it counts as in use.
		tr, err := d.Tick(ctx, uuid0, "worker")
		Expect(err).ToNot(HaveOccurred())
		Expect(tr.Status).To(Equal(store.TickPrevious))

		// The next rotation would evict it: it defers and records when the
		// deferral began.
		res2, err := d.RotateSecret(ctx, home, "api_key", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res2.Status).To(Equal(store.RotateDeferred))
		Expect(res2.Forced).To(BeFalse())
		Expect(secretValue(GinkgoT(), d, home, "api_key")).To(Equal(res.Value))
		md := metadataOf(GinkgoT(), d, home, "api_key")
		Expect(md.DeferredSince).ToNot(BeNil())
		since1 := *md.DeferredSince

		// A further deferral keeps the original marker, so the deferred duration
		// grows from the first deferral.
		res3, err := d.RotateSecret(ctx, home, "api_key", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res3.Status).To(Equal(store.RotateDeferred))
		md = metadataOf(GinkgoT(), d, home, "api_key")
		Expect(md.DeferredSince).ToNot(BeNil())
		Expect(md.DeferredSince.Equal(since1)).To(BeTrue())

		// Backdating the marker past max_defer forces the rotation.
		rewriteMetadata(GinkgoT(), d, conn, home, "api_key", func(md *store.SecretMetadata) {
			past := time.Now().UTC().Add(-8 * 24 * time.Hour)
			md.DeferredSince = &past
		})
		res4, err := d.RotateSecret(ctx, home, "api_key", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res4.Status).To(Equal(store.RotateApplied))
		Expect(res4.Forced).To(BeTrue())
		Expect(res4.Value).ToNot(Equal(res.Value))
		Expect(res4.Evicted).To(Equal(uuid0))
		md = metadataOf(GinkgoT(), d, home, "api_key")
		Expect(md.DeferredSince).To(BeNil())
		tr, err = d.Tick(ctx, uuid0, "worker")
		Expect(err).ToNot(HaveOccurred())
		Expect(tr.Status).To(Equal(store.TickRetired))
	})

	// TestSecretRotationDeferDisabled checks that defer_if_active: false rotates
	// straight through a recently used version.
	It("rotates straight through a recently used version when defer is disabled", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()
		home := seedProject(GinkgoT(), d, "home")

		s := versionSetting(2, 7*24*time.Hour)
		off := false
		s.Rotation.DeferIfActive = &off
		addVersionedSecret(GinkgoT(), d, home, "tok", "v0", s)

		_, err := d.RotateSecret(ctx, home, "tok", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		uuid0 := metadataOf(GinkgoT(), d, home, "tok").Versions[1].UUID
		_, err = d.Tick(ctx, uuid0, "worker")
		Expect(err).ToNot(HaveOccurred())
		res2, err := d.RotateSecret(ctx, home, "tok", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res2.Status).To(Equal(store.RotateApplied))
		Expect(res2.Forced).To(BeFalse())
		Expect(res2.Evicted).To(Equal(uuid0))
	})

	// TestSecretRotationMaxDeferZero checks that max_defer 0 never forces: the
	// rotation defers indefinitely while the evicted version is in use.
	It("defers indefinitely when max defer is zero", func() {
		ctx := context.Background()
		d, dsn := openTestDB(GinkgoT())
		defer d.Close()
		conn := testutil.SQLDB(GinkgoT(), dsn)
		home := seedProject(GinkgoT(), d, "home")

		addVersionedSecret(GinkgoT(), d, home, "tok", "v0", versionSetting(2, 0))
		_, err := d.RotateSecret(ctx, home, "tok", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		uuid0 := metadataOf(GinkgoT(), d, home, "tok").Versions[1].UUID
		_, err = d.Tick(ctx, uuid0, "worker")
		Expect(err).ToNot(HaveOccurred())
		res2, err := d.RotateSecret(ctx, home, "tok", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res2.Status).To(Equal(store.RotateDeferred))
		rewriteMetadata(GinkgoT(), d, conn, home, "tok", func(md *store.SecretMetadata) {
			past := time.Now().UTC().Add(-100 * 24 * time.Hour)
			md.DeferredSince = &past
		})
		res3, err := d.RotateSecret(ctx, home, "tok", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res3.Status).To(Equal(store.RotateDeferred))
		Expect(res3.Forced).To(BeFalse())
	})

	// TestSecretRotationSkipDefer checks that admin actions (SkipDefer) bypass the
	// defer gate without being reported as forced.
	It("lets an admin action bypass the defer gate without reporting forced", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()
		home := seedProject(GinkgoT(), d, "home")

		addVersionedSecret(GinkgoT(), d, home, "tok", "v0", versionSetting(2, 7*24*time.Hour))
		_, err := d.RotateSecret(ctx, home, "tok", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		uuid0 := metadataOf(GinkgoT(), d, home, "tok").Versions[1].UUID
		_, err = d.Tick(ctx, uuid0, "worker")
		Expect(err).ToNot(HaveOccurred())
		res2, err := d.RotateSecret(ctx, home, "tok", store.RotateOptions{SkipDefer: true})
		Expect(err).ToNot(HaveOccurred())
		Expect(res2.Status).To(Equal(store.RotateApplied))
		Expect(res2.Forced).To(BeFalse())
		Expect(res2.Evicted).To(Equal(uuid0))
	})

	// TestSecretTicker checks ticker statuses, the per-client debounce, and client
	// pruning.
	It("reports ticker statuses, debounces repeats and prunes idle clients", func() {
		ctx := context.Background()
		d, dsn := openTestDB(GinkgoT())
		defer d.Close()
		conn := testutil.SQLDB(GinkgoT(), dsn)
		home := seedProject(GinkgoT(), d, "home")

		addVersionedSecret(GinkgoT(), d, home, "tok", "v0", versionSetting(2, 7*24*time.Hour))
		cur := metadataOf(GinkgoT(), d, home, "tok").Current

		// Ticking the current version records the client.
		tr, err := d.Tick(ctx, cur, "c1")
		Expect(err).ToNot(HaveOccurred())
		Expect(tr.Status).To(Equal(store.TickCurrent))
		Expect(tr.Current).To(Equal(cur))
		// An immediate repeat from the same client is debounced: still current,
		// and the client map is not rewritten.
		md := metadataOf(GinkgoT(), d, home, "tok")
		firstTick := md.Versions[0].Clients["c1"]
		tr, err = d.Tick(ctx, cur, "c1")
		Expect(err).ToNot(HaveOccurred())
		Expect(tr.Status).To(Equal(store.TickCurrent))
		md = metadataOf(GinkgoT(), d, home, "tok")
		Expect(md.Versions[0].Clients["c1"].Equal(firstTick)).To(BeTrue())
		// A different client is recorded alongside.
		_, err = d.Tick(ctx, cur, "c2")
		Expect(err).ToNot(HaveOccurred())
		md = metadataOf(GinkgoT(), d, home, "tok")
		Expect(md.Versions[0].Clients).To(HaveKey("c1"))

		// After a rotation the same UUID is previous (and stale).
		res, err := d.RotateSecret(ctx, home, "tok", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		tr, err = d.Tick(ctx, cur, "c1")
		Expect(err).ToNot(HaveOccurred())
		Expect(tr.Status).To(Equal(store.TickPrevious))
		Expect(tr.Stale).To(BeTrue())
		Expect(tr.Current).To(Equal(res.UUID))

		// Age the previous version out of the "last hour" window so the next
		// rotation evicts it instead of deferring on a recently used version.
		rewriteMetadata(GinkgoT(), d, conn, home, "tok", func(md *store.SecretMetadata) {
			old := time.Now().UTC().Add(-2 * time.Hour)
			if md.Versions[1].Clients == nil {
				md.Versions[1].Clients = map[string]time.Time{}
			}
			md.Versions[1].LastUsed = old
			md.Versions[1].Clients["c1"] = old
		})

		// After another rotation (coexisting 2) the UUID is retired.
		res2, err := d.RotateSecret(ctx, home, "tok", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res2.Evicted).To(Equal(cur))
		tr, err = d.Tick(ctx, cur, "c1")
		Expect(err).ToNot(HaveOccurred())
		Expect(tr.Status).To(Equal(store.TickRetired))
		Expect(tr.Current).To(Equal(res2.UUID))

		// Unknown UUIDs and missing clients are errors.
		_, err = d.Tick(ctx, uuid.NewString(), "c1")
		Expect(err).To(MatchError(store.ErrNotFound))
		_, err = d.Tick(ctx, cur, "")
		Expect(err).To(HaveOccurred())

		// A client idle beyond 30 days is pruned by the next tick.
		rewriteMetadata(GinkgoT(), d, conn, home, "tok", func(md *store.SecretMetadata) {
			idle := time.Now().UTC().Add(-31 * 24 * time.Hour)
			if md.Versions[0].Clients == nil {
				md.Versions[0].Clients = map[string]time.Time{}
			}
			md.Versions[0].Clients["ancient"] = idle
		})
		_, err = d.Tick(ctx, res2.UUID, "fresh")
		Expect(err).ToNot(HaveOccurred())
		md = metadataOf(GinkgoT(), d, home, "tok")
		Expect(md.Versions[0].Clients).ToNot(HaveKey("ancient"))
	})

	// TestSecretRotationSchedulingAndSilence checks which secrets the housekeeping
	// pass sees: only secrets past their next rotation are due, silence is
	// reported but only for secrets with a usage baseline.
	It("reports only due secrets and flags silence only with a usage baseline", func() {
		ctx := context.Background()
		d, dsn := openTestDB(GinkgoT())
		defer d.Close()
		conn := testutil.SQLDB(GinkgoT(), dsn)
		home := seedProject(GinkgoT(), d, "home")

		dbSetting := versionSetting(2, 7*24*time.Hour)
		dbSetting.Rotation.Silence = store.Duration(24 * time.Hour)
		addVersionedSecret(GinkgoT(), d, home, "db_password", "v0", dbSetting)
		// A zero-period secret is never due and carries no silence window, so
		// it is neither due nor ever reported as silent.
		manual := versionSetting(2, 7*24*time.Hour)
		manual.Rotation.Period = 0
		addVersionedSecret(GinkgoT(), d, home, "manual", "v0", manual)

		now := time.Now().UTC()
		due, err := d.ListDueRotations(ctx, now)
		Expect(err).ToNot(HaveOccurred())
		Expect(due).To(BeEmpty())

		// Backdating next_rotation makes the secret due.
		rewriteMetadata(GinkgoT(), d, conn, home, "db_password", func(md *store.SecretMetadata) {
			past := now.Add(-time.Hour)
			md.NextRotation = &past
		})
		due, err = d.ListDueRotations(ctx, now)
		Expect(err).ToNot(HaveOccurred())
		Expect(due).To(HaveLen(1))
		Expect(due[0].ProjectID).To(Equal(home))
		Expect(due[0].Name).To(Equal("db_password"))

		// Rotating reschedules it out of the due set.
		_, err = d.RotateSecret(ctx, home, "db_password", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		due, err = d.ListDueRotations(ctx, now)
		Expect(err).ToNot(HaveOccurred())
		Expect(due).To(BeEmpty())

		// Silence: a never-used secret has no baseline and is not reported; a
		// secret that was read and then goes quiet past its own window is.
		sil, err := d.CheckSilence(ctx, time.Now().UTC())
		Expect(err).ToNot(HaveOccurred())
		Expect(sil).To(BeEmpty())
		_, _, err = d.ReadSecret(ctx, home, "db_password")
		Expect(err).ToNot(HaveOccurred())
		sil, err = d.CheckSilence(ctx, time.Now().UTC())
		Expect(err).ToNot(HaveOccurred())
		Expect(sil).To(BeEmpty())
		sil, err = d.CheckSilence(ctx, time.Now().UTC().Add(25*time.Hour))
		Expect(err).ToNot(HaveOccurred())
		Expect(sil).To(HaveLen(1))
		Expect(sil[0].ProjectID).To(Equal(home))
		Expect(sil[0].Name).To(Equal("db_password"))
		Expect(sil[0].SilentFor).To(Equal(24 * time.Hour))
	})

	// TestSecretDeletionRemovesCompanions checks the deletion invariant: removing
	// a secret removes every companion and its version-index rows, so no version
	// or previous value outlives the secret.
	It("removes all companions and version rows with the secret", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()
		home := seedProject(GinkgoT(), d, "home")

		addVersionedSecret(GinkgoT(), d, home, "tok", "v0", versionSetting(2, 7*24*time.Hour))
		_, err := d.RotateSecret(ctx, home, "tok", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		md := metadataOf(GinkgoT(), d, home, "tok")
		seen := map[string]bool{}
		for _, v := range md.Versions {
			seen[v.UUID] = true
		}

		Expect(d.DeleteSecret(ctx, home, "tok")).To(Succeed())
		_, err = d.Secret(ctx, home, "tok")
		Expect(err).To(MatchError(store.ErrNotFound))
		for _, companion := range []string{store.SettingName("tok"), store.MetadataName("tok"), store.OldValuesName("tok")} {
			_, err = d.Secret(ctx, home, companion)
			Expect(err).To(MatchError(store.ErrNotFound))
		}
		for u := range seen {
			_, _, err = d.VersionOf(ctx, u)
			Expect(err).To(MatchError(store.ErrNotFound))
		}
		_, err = d.Tick(ctx, md.Current, "worker")
		Expect(err).To(MatchError(store.ErrNotFound))
	})

	// TestSecretLegacyHistoryReadAsEmpty checks that a legacy string-array
	// __old_values__ companion (written before the secret was versioned) is read
	// as an empty history rather than corrupting a rotation.
	It("reads a legacy string-array history as empty", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()
		home := seedProject(GinkgoT(), d, "home")

		// Two legacy rotations leave a plain-string history.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "db_password", Value: "old1"})).To(Succeed())
		_, err := d.UpdateSecret(ctx, home, "db_password", "old2")
		Expect(err).ToNot(HaveOccurred())
		hist, err := d.Secret(ctx, home, store.OldValuesName("db_password"))
		Expect(err).ToNot(HaveOccurred())
		var legacy []string
		Expect(json.Unmarshal([]byte(hist.Value), &legacy)).To(Succeed())
		Expect(legacy).To(Equal([]string{"old1"}))

		// Versioning the secret and rotating replaces the legacy history with the
		// versioned one; the pre-versioning value is not carried over.
		Expect(d.SetSecretSetting(ctx, home, "db_password", versionSetting(2, 7*24*time.Hour))).To(Succeed())
		md := metadataOf(GinkgoT(), d, home, "db_password")
		prevUUID := md.Current
		_, err = d.RotateSecret(ctx, home, "db_password", store.RotateOptions{})
		Expect(err).ToNot(HaveOccurred())
		got := oldValuesOf(GinkgoT(), d, home, "db_password")
		Expect(got).To(HaveLen(1))
		Expect(got[0].UUID).To(Equal(prevUUID))
		Expect(got[0].Value).To(Equal("old2"))
	})

	// TestSecretSettingManagement checks SetSecretSetting validation, seeding, and
	// rescheduling, and ReadSecret on a never-versioned secret.
	It("validates settings, schedules the first rotation and unschedules with a zero period", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()
		home := seedProject(GinkgoT(), d, "home")

		// A setting is a companion of a secret: it needs the secret to exist.
		bad := store.Setting{Type: "secret", Generator: store.Generator{Kind: "random"}}
		Expect(d.SetSecretSetting(ctx, home, "ghost", bad)).To(MatchError(store.ErrNotFound))
		Expect(d.SetSecretSetting(ctx, home, store.SettingName("x"), bad)).To(MatchError(store.ErrReservedSecretName))
		// Invalid settings are rejected before they are stored.
		Expect(d.SetSecretSetting(ctx, home, "x", store.Setting{Type: "wat"})).To(HaveOccurred())
		Expect(d.SetSecretSetting(ctx, home, "x", store.Setting{Type: "secret", Generator: store.Generator{Kind: "nope"}})).
			To(HaveOccurred())

		// A never-versioned secret reads without a UUID.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "plain", Value: "v"})).To(Succeed())
		value, u, err := d.ReadSecret(ctx, home, "plain")
		Expect(err).ToNot(HaveOccurred())
		Expect(value).To(Equal("v"))
		Expect(u).To(BeEmpty())

		// Setting a period schedules the first rotation; replacing it with a
		// zero period unschedules it.
		addVersionedSecret(GinkgoT(), d, home, "tok", "v0", versionSetting(1, 7*24*time.Hour))
		md := metadataOf(GinkgoT(), d, home, "tok")
		Expect(md.NextRotation).ToNot(BeNil())
		pid, name, err := d.VersionOf(ctx, md.Current)
		Expect(err).ToNot(HaveOccurred())
		Expect(pid).To(Equal(home))
		Expect(name).To(Equal("tok"))
		noPeriod := versionSetting(1, 7*24*time.Hour)
		noPeriod.Rotation.Period = 0
		Expect(d.SetSecretSetting(ctx, home, "tok", noPeriod)).To(Succeed())
		md = metadataOf(GinkgoT(), d, home, "tok")
		Expect(md.NextRotation).To(BeNil())
		setting, found, err := d.SecretSetting(ctx, home, "tok")
		Expect(err).ToNot(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(setting.Rotation.Period.AsDuration()).To(BeZero())
	})
})
