package auth

import (
	"fmt"
	"slices"
	"strings"
)

// Role is a coarse permission level assigned to an authenticated identity.
// Roles are ordered: none < viewer < machine < user < secret-manager < admin.
type Role string

// The built-in roles.
const (
	RoleNone          Role = "none"           // Authenticated, but no perms
	RoleViewer        Role = "viewer"         // Viewer/Read Only role
	RoleMachine       Role = "machine"        // Role for service accounts
	RoleUser          Role = "user"           // viewer role + trigger jobs and accept hosts keys
	RoleSecretManager Role = "secret-manager" // user role + manage secrets
	RoleAdmin         Role = "admin"          // Full set of version
)

var roleOrder = []Role{RoleNone, RoleViewer, RoleMachine, RoleUser, RoleSecretManager, RoleAdmin}

// ParseRole parses a role name from configuration or an identity claim.
func ParseRole(s string) (Role, error) {
	r := Role(strings.ToLower(strings.TrimSpace(s)))
	if r.rank() >= 0 {
		return r, nil
	}
	return "", fmt.Errorf("auth: unknown role %q (want none, viewer, machine, user, secret-manager or admin)", s)
}

func (r Role) rank() int { return slices.Index(roleOrder, r) }

// AtLeast reports whether r grants at least the requested role.
func (r Role) AtLeast(other Role) bool {
	return r.rank() >= other.rank()
}

// RoleSettings maps identities to roles: global resolution takes the highest of default and group
// roles; project mappings (Projects) only raise the role for that one project (see ResolveFor).
type RoleSettings struct {
	Default  Role
	Groups   map[string]Role
	Projects map[string]map[string]Role
}

func parseRoleMap(raw map[string]string, prefix string) (map[string]Role, error) {
	out := make(map[string]Role, len(raw))
	for name, v := range raw {
		role, err := ParseRole(v)
		if err != nil {
			return nil, fmt.Errorf("auth: %sgroup %q: %w", prefix, name, err)
		}
		out[name] = role
	}
	return out, nil
}

// NewRoleSettings builds RoleSettings from raw configuration values,
// validating every role name. An empty default becomes RoleViewer.
func NewRoleSettings(defaultRole string, groups map[string]string, projects map[string]map[string]string) (*RoleSettings, error) {
	def := RoleViewer
	if strings.TrimSpace(defaultRole) != "" {
		parsed, err := ParseRole(defaultRole)
		if err != nil {
			return nil, err
		}
		def = parsed
	}
	parsedGroups, err := parseRoleMap(groups, "")
	if err != nil {
		return nil, err
	}
	parsedProjects := make(map[string]map[string]Role, len(projects))
	for project, byGroup := range projects {
		mapping, err := parseRoleMap(byGroup, fmt.Sprintf("project %q ", project))
		if err != nil {
			return nil, err
		}
		parsedProjects[project] = mapping
	}
	return &RoleSettings{Default: def, Groups: parsedGroups, Projects: parsedProjects}, nil
}

func raiseByGroups(role Role, groups []string, mapping map[string]Role) Role {
	for _, g := range groups {
		if r, ok := mapping[g]; ok && r.AtLeast(role) {
			role = r
		}
	}
	return role
}

// Resolve returns the role for username given its group memberships.
// A nil or zero settings means authentication is unrestricted: admin.
func (rs *RoleSettings) Resolve(_ string, groups []string) Role {
	if rs == nil {
		return RoleAdmin
	}
	return raiseByGroups(rs.Default, groups, rs.Groups)
}

// ResolveFor returns the role username holds in one project: the highest of the
// global resolution and the project's group mappings, which only ever raise it.
func (rs *RoleSettings) ResolveFor(username string, groups []string, project string) Role {
	if rs == nil {
		return RoleAdmin
	}
	return raiseByGroups(rs.Resolve(username, groups), groups, rs.Projects[project])
}

// ResolveLocal returns the role for a local account: the highest of what settings
// resolve and the roles stored with the account; unknown names are skipped.
func (rs *RoleSettings) ResolveLocal(username string, roles []string) Role {
	role := rs.Resolve(username, nil)
	for _, raw := range roles {
		if r, err := ParseRole(raw); err == nil && r.AtLeast(role) {
			role = r
		}
	}
	return role
}
