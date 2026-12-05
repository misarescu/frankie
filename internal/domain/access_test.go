package domain

import (
	"slices"
	"testing"
)

// M15.2 / D205: the catalogue, the sets built from it and the presets.
func TestNewPermissionSet_M15_2(t *testing.T) {
	tests := []struct {
		name    string
		in      []Permission
		want    PermissionSet
		wantErr bool
	}{
		{"empty gets view", nil, PermissionSet{PermViewProject}, false},
		{"sorted and unique", []Permission{PermRunIssues, PermRunIssues, PermViewProject}, PermissionSet{PermRunIssues, PermViewProject}, false},
		{"unknown", []Permission{"nope"}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewPermissionSet(tt.in...)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && !slices.Equal(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPermissionSetHas_M15_2(t *testing.T) {
	s, _ := NewPermissionSet(PermRunIssues)
	if !s.Has(PermRunIssues) || !s.Has(PermViewProject) || s.Has(PermDecideReleases) {
		t.Fatalf("Has wrong for %v", s)
	}
}

func TestPresetRoles_M15_2(t *testing.T) {
	by := map[string]ProjectRole{}
	for _, r := range PresetRoles {
		by[r.Name] = r
		if !r.Preset || !r.Permissions.Has(PermViewProject) {
			t.Errorf("preset %s is not a preset or lacks project.view", r.Name)
		}
	}
	if len(by[PresetAdmin].Permissions) != len(Permissions) {
		t.Errorf("admin holds %d of %d", len(by[PresetAdmin].Permissions), len(Permissions))
	}
	if by[PresetMember].Permissions.Has(PermManageMembers) || !by[PresetMember].Permissions.Has(PermProjectSettings) {
		t.Errorf("member = %v", by[PresetMember].Permissions)
	}
	if len(by[PresetViewer].Permissions) != 1 {
		t.Errorf("viewer = %v", by[PresetViewer].Permissions)
	}
}

// M20, D247: verify.run is in the catalogue and in the admin and member presets.
func TestPermRunVerifyInPresets_M20(t *testing.T) {
	if !ValidPermission(PermRunVerify) || PermRunVerify != "verify.run" {
		t.Fatalf("verify.run is not in the catalogue")
	}
	for _, r := range PresetRoles {
		if want := r.Name != PresetViewer; r.Permissions.Has(PermRunVerify) != want {
			t.Errorf("preset %s: verify.run = %v, want %v", r.Name, !want, want)
		}
	}
}

func TestValidateRoleName_M15_2(t *testing.T) {
	for name, ok := range map[string]bool{"releaser-less": true, "a": true, "Admin": false, "1a": false, "": false, "a_b": false, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": false} {
		if (ValidateRoleName(name) == nil) != ok {
			t.Errorf("ValidateRoleName(%q) valid=%v, want %v", name, !ok, ok)
		}
	}
}

func TestPermissionCatalogue_M15_2(t *testing.T) {
	seen := map[Permission]bool{}
	for _, p := range Permissions {
		if seen[p.Key] || p.Label == "" {
			t.Errorf("duplicate or unlabeled permission %q", p.Key)
		}
		seen[p.Key] = true
	}
}
