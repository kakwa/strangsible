package auth

import (
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ParseRole", func() {
	for _, tc := range []struct {
		in   string
		want Role
	}{
		{"none", RoleNone},
		{" None ", RoleNone},
		{"machine", RoleMachine},
		{"Machine", RoleMachine},
		{"viewer", RoleViewer},
		{"Viewer", RoleViewer},
		{" USER ", RoleUser},
		{"secret-manager", RoleSecretManager},
		{" Secret-Manager ", RoleSecretManager}, // case-insensitive, whitespace trimmed
		{"admin", RoleAdmin},
		{" viewer ", RoleViewer}, // surrounding whitespace is trimmed
	} {
		It(fmt.Sprintf("parses %q", tc.in), func() {
			got, err := ParseRole(tc.in)
			Expect(err).ToNot(HaveOccurred())
			Expect(got).To(Equal(tc.want))
		})
	}

	for _, in := range []string{"", "root", "owner", "superuser"} {
		It(fmt.Sprintf("rejects %q", in), func() {
			_, err := ParseRole(in)
			Expect(err).To(HaveOccurred())
		})
	}
})

var _ = Describe("Role", func() {
	// The full order: none < viewer < machine < user < secret-manager < admin.
	cases := []struct {
		role    Role
		min     Role
		atLeast bool
	}{
		{RoleAdmin, RoleSecretManager, true},
		{RoleAdmin, RoleUser, true},
		{RoleSecretManager, RoleUser, true},
		{RoleSecretManager, RoleAdmin, false},
		{RoleUser, RoleMachine, true},
		{RoleUser, RoleViewer, true},
		{RoleMachine, RoleViewer, true},
		{RoleMachine, RoleUser, false},
		{RoleViewer, RoleMachine, false},
		{RoleViewer, RoleUser, false},
		{RoleUser, RoleAdmin, false},
		{RoleViewer, RoleViewer, true},
		{RoleMachine, RoleMachine, true},
		{RoleNone, RoleViewer, false},
		{RoleNone, RoleNone, true},
		{"", RoleViewer, true}, // the zero role ranks at viewer level
		{"", RoleUser, false},
		{"", RoleMachine, false},
	}
	for _, tc := range cases {
		It(fmt.Sprintf("%q is at least %q", tc.role, tc.min), func() {
			Expect(tc.role.AtLeast(tc.min)).To(Equal(tc.atLeast))
		})
	}

	It("Require succeeds when the role grants the minimum", func() {
		Expect(RoleUser.Require(RoleViewer)).ToNot(HaveOccurred())
	})

	It("Require fails when the role is below the minimum", func() {
		Expect(RoleViewer.Require(RoleUser)).To(HaveOccurred())
	})
})

var _ = Describe("RoleSettings", func() {
	It("defaults to viewer when no default role is configured", func() {
		rs, err := NewRoleSettings("", nil, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.Default).To(Equal(RoleViewer))
		Expect(rs.Resolve("alice", nil)).To(Equal(RoleViewer))
	})

	It("denies identities with no explicit mapping when default is none", func() {
		rs, err := NewRoleSettings("none", map[string]string{"admins": "admin"}, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.Default).To(Equal(RoleNone))
		// No mapping: denied (below viewer).
		Expect(rs.Resolve("stranger", nil)).To(Equal(RoleNone))
		Expect(rs.Resolve("stranger", nil).AtLeast(RoleViewer)).To(BeFalse())
		// Group mapping still grants access.
		Expect(rs.Resolve("stranger", []string{"admins"})).To(Equal(RoleAdmin))
	})

	It("applies a configured default and never downgrades below it", func() {
		rs, err := NewRoleSettings("admin", map[string]string{"ops": "user"}, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.Resolve("anyone", nil)).To(Equal(RoleAdmin))
		// A group entry below the default never downgrades.
		Expect(rs.Resolve("bob", []string{"ops"})).To(Equal(RoleAdmin))
	})

	It("rejects an invalid default or group role", func() {
		_, err := NewRoleSettings("superuser", nil, nil)
		Expect(err).To(HaveOccurred())
		_, err = NewRoleSettings("viewer", map[string]string{"g": "nope"}, nil)
		Expect(err).To(HaveOccurred())
	})

	It("resolves the highest of the default and group roles", func() {
		rs, err := NewRoleSettings("viewer",
			map[string]string{"ops": "user", "admins": "admin", "machines": "machine"},
			nil,
		)
		Expect(err).ToNot(HaveOccurred())

		// Unknown identity: the default role.
		Expect(rs.Resolve("carol", nil)).To(Equal(RoleViewer))
		// A group entry raises an unlisted user.
		Expect(rs.Resolve("dave", []string{"ops"})).To(Equal(RoleUser))
		// The highest of several group entries wins.
		Expect(rs.Resolve("bob", []string{"ops", "admins"})).To(Equal(RoleAdmin))
		// A lower group never downgrades a higher one.
		Expect(rs.Resolve("alice", []string{"ops", "admins", "machines"})).To(Equal(RoleAdmin))
		// Unknown groups are ignored.
		Expect(rs.Resolve("carol", []string{"nobody"})).To(Equal(RoleViewer))
		// A machine mapping is kept even though it ranks below the viewer
		// default: the identity is a deliberate machine account.
		Expect(rs.Resolve("cron", []string{"machines"})).To(Equal(RoleMachine))
	})

	// Nil settings mean authentication is on but roles are unconfigured:
	// everyone is admin, as before the role feature existed.
	It("resolves admin when settings is nil", func() {
		var rs *RoleSettings
		Expect(rs.Resolve("alice", nil)).To(Equal(RoleAdmin))
	})
})

var _ = Describe("ResolveLocal", func() {
	It("raises the stored roles on top of the default", func() {
		rs, err := NewRoleSettings("viewer", nil, nil)
		Expect(err).ToNot(HaveOccurred())
		// No stored roles: the default.
		Expect(rs.ResolveLocal("carol", nil)).To(Equal(RoleViewer))
		Expect(rs.ResolveLocal("bob", []string{"user"})).To(Equal(RoleUser))
		Expect(rs.ResolveLocal("alice", []string{"admin"})).To(Equal(RoleAdmin))
		// Several stored roles: the highest wins.
		Expect(rs.ResolveLocal("dave", []string{"viewer", "secret-manager"})).To(Equal(RoleSecretManager))
		// Machine ranks above viewer, so an explicit machine store wins.
		Expect(rs.ResolveLocal("erin", []string{"machine"})).To(Equal(RoleMachine))
	})

	It("skips unknown stored role names", func() {
		rs, err := NewRoleSettings("viewer", nil, nil)
		Expect(err).ToNot(HaveOccurred())
		// Hand-edited rows may carry names that no longer parse; they are
		// ignored rather than fatal.
		Expect(rs.ResolveLocal("alice", []string{"root", "admin"})).To(Equal(RoleAdmin))
		Expect(rs.ResolveLocal("bob", []string{"nope"})).To(Equal(RoleViewer))
	})

	It("resolves admin when settings is nil regardless of stored roles", func() {
		var rs *RoleSettings
		Expect(rs.ResolveLocal("alice", []string{"viewer"})).To(Equal(RoleAdmin))
	})
})

var _ = Describe("ResolveFor", func() {
	It("raises the global role through a project's group mappings", func() {
		rs, err := NewRoleSettings("viewer",
			map[string]string{"ops": "user"},
			map[string]map[string]string{
				"web": {"ops": "secret-manager", "admins": "admin"},
			},
		)
		Expect(err).ToNot(HaveOccurred())
		// The project mapping raises the global role for that project only.
		Expect(rs.ResolveFor("alice", []string{"ops"}, "web")).To(Equal(RoleSecretManager))
		// Another project keeps the global resolution.
		Expect(rs.ResolveFor("alice", []string{"ops"}, "db")).To(Equal(RoleUser))
		// No groups: the global role.
		Expect(rs.ResolveFor("carol", nil, "web")).To(Equal(RoleViewer))
		// The highest of the global and project mappings wins.
		Expect(rs.ResolveFor("bob", []string{"ops", "admins"}, "web")).To(Equal(RoleAdmin))
		// A project mapping never lowers the global role.
		Expect(rs.ResolveFor("bob", []string{"admins"}, "web")).To(Equal(RoleAdmin))
	})

	It("keeps a project without mappings identical to the global resolution", func() {
		rs, err := NewRoleSettings("viewer", map[string]string{"ops": "user"}, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.ResolveFor("alice", []string{"ops"}, "web")).To(Equal(RoleUser))
		Expect(rs.ResolveFor("alice", []string{"ops"}, "")).To(Equal(RoleUser))
	})

	It("rejects an invalid project role", func() {
		_, err := NewRoleSettings("viewer", nil, map[string]map[string]string{
			"web": {"ops": "nope"},
		})
		Expect(err).To(HaveOccurred())
	})

	It("resolves admin when settings is nil", func() {
		var rs *RoleSettings
		Expect(rs.ResolveFor("alice", []string{"ops"}, "web")).To(Equal(RoleAdmin))
	})
})

// Require reports an error when role does not grant at least min.
func (role Role) Require(min Role) error {
	if role.AtLeast(min) {
		return nil
	}
	return fmt.Errorf("auth: role %q cannot perform this action (requires %q)", role, min)
}
