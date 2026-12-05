package domain

import (
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
)

// Permission is one thing a person may do in a project (D188). The catalogue
// is closed: an administrator composes roles from it but cannot add to it.
type Permission string

const (
	PermViewProject     Permission = "project.view"
	PermRunIssues       Permission = "issues.run"
	PermWriteIssues     Permission = "issues.write"
	PermEditSpecs       Permission = "specs.edit"
	PermDecideChanges   Permission = "gates.changes"
	PermDecideReleases  Permission = "gates.releases"
	PermInteractAgents  Permission = "agents.interact"
	PermRunVerify       Permission = "verify.run"
	PermEditWorkflows   Permission = "workflows.edit"
	PermProjectSettings Permission = "project.settings"
	PermManageMembers   Permission = "members.manage"
)

// PermissionInfo describes a permission for the roles editor.
type PermissionInfo struct {
	Key         Permission
	Label       string
	Description string
}

// Permissions is the ordered catalogue, the only source of truth.
var Permissions = []PermissionInfo{
	{PermViewProject, "See the project", "Read the project's issues, runs, releases, approvals and settings. Every role has it."},
	{PermRunIssues, "Start, retry, cancel and complete issues", "Ask Frankie to start issues, re-run failed ones, cancel them and complete parents."},
	{PermWriteIssues, "Write issues and plan", "Create issues and ideas, plan and split stories, and decide plans."},
	{PermEditSpecs, "Edit specs and decide spec approvals", "Edit an issue's spec and approve or reject a refined spec."},
	{PermDecideChanges, "Decide change-request gates", "Approve, request changes or reject at gates on an issue's change request: protected changes, merge approval and other human gates."},
	{PermDecideReleases, "Decide release gates", "Approve or reject a release at a stage's human gate, and resume a flag rollout."},
	{PermInteractAgents, "Answer agents, steer and abort steps", "Answer an agent's question, steer a running step or abort it."},
	{PermRunVerify, "Start Verify runs", "Start a Verify run of a target on demand and ask for the feature map to be written (M20, D247)."},
	{PermEditWorkflows, "Edit workflows and roles", "Change the project's workflows and agent roles."},
	{PermProjectSettings, "Edit project settings and repositories", "Change the project's settings and the order of its repositories."},
	{PermManageMembers, "Manage the project's members", "Add and remove the project's members and set each one's role."},
}

// ValidPermission reports whether p is in the catalogue.
func ValidPermission(p Permission) bool {
	return slices.ContainsFunc(Permissions, func(i PermissionInfo) bool { return i.Key == p })
}

// PermissionLabel is the catalogue label of p, or p itself when unknown.
func PermissionLabel(p Permission) string {
	for _, i := range Permissions {
		if i.Key == p {
			return i.Label
		}
	}
	return string(p)
}

// PermissionSet is sorted, holds no duplicates and always contains
// PermViewProject; build one with NewPermissionSet.
type PermissionSet []Permission

// NewPermissionSet validates, de-duplicates, sorts and adds PermViewProject.
func NewPermissionSet(perms ...Permission) (PermissionSet, error) {
	out := PermissionSet{PermViewProject}
	for _, p := range perms {
		if !ValidPermission(p) {
			return nil, fmt.Errorf("unknown permission %q", p)
		}
		out = append(out, p)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// AllPermissions is every permission in the catalogue.
func AllPermissions() PermissionSet {
	out := make(PermissionSet, len(Permissions))
	for i, p := range Permissions {
		out[i] = p.Key
	}
	slices.Sort(out)
	return out
}

// Has reports whether the set holds p.
func (s PermissionSet) Has(p Permission) bool {
	_, found := slices.BinarySearch(s, p)
	return found
}

// ProjectRole is a named permission set an administrator defines (D188).
type ProjectRole struct {
	Name        string
	Description string
	Permissions PermissionSet
	// Preset marks admin, member and viewer: editable, never deleted or renamed.
	Preset    bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Names of the preset roles.
const (
	PresetAdmin  = "admin"
	PresetMember = "member"
	PresetViewer = "viewer"
)

// PresetRoles are the roles the migration seeds.
var PresetRoles = func() []ProjectRole {
	member := slices.DeleteFunc(AllPermissions(), func(p Permission) bool { return p == PermManageMembers })
	return []ProjectRole{
		{Name: PresetAdmin, Description: "Everything in the project, including its members.", Permissions: AllPermissions(), Preset: true},
		{Name: PresetMember, Description: "Everything in the project except managing its members.", Permissions: member, Preset: true},
		{Name: PresetViewer, Description: "Read the project.", Permissions: PermissionSet{PermViewProject}, Preset: true},
	}
}()

var roleNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidateRoleName checks a role name: 1-32 lowercase letters, digits and
// hyphens, starting with a letter.
func ValidateRoleName(name string) error {
	if !roleNameRE.MatchString(name) {
		return fmt.Errorf("role name %q must be 1-32 lowercase letters, digits or '-', starting with a letter", name)
	}
	return nil
}

// ProjectAccess is a person's access to one project: the role they hold
// there and what it permits (D187).
type ProjectAccess struct {
	ProjectID   uuid.UUID
	Prefix      string
	Role        string
	Permissions PermissionSet
}
