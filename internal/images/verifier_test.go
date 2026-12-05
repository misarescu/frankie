package images

import (
	"context"
	"strings"
	"testing"
)

func testVerifierSetup() VerifierSetup {
	return VerifierSetup{
		Base:   "ghcr.io/misarescu/frankie-verifier:sha-abc",
		Script: []byte("#!/usr/bin/env bash\nset -euo pipefail\nnpm install --global @redocly/cli\n"),
	}
}

// M20, D249: a project's setup script is the one layer appended to the platform's
// verifier image, mirrored into the cluster's registry like a toolchain's base.
func TestVerifierSetupRecipe(t *testing.T) {
	cm, job, err := BuildResources(testConfig(), BuildRequest{Repository: "verifiers/misarescu/frankie", Spec: testVerifierSetup()})
	if err != nil {
		t.Fatal(err)
	}
	files := contextFiles(t, cm)
	if len(files) != 1 || files["setup.sh"] != string(testVerifierSetup().Script) {
		t.Errorf("context = %v; want the script as setup.sh", files)
	}
	spec := job.Spec.Template.Spec
	install, push := spec.InitContainers[0], spec.Containers[0]
	if install.Image != testVerifierSetup().Base {
		t.Errorf("the script runs in %q, want the verifier image", install.Image)
	}
	if got := flagValue(install.Command, "--run"); got != "bash setup.sh" {
		t.Errorf("--run = %q", got)
	}
	if got := flagValue(install.Command, "--dir"); got != "/workspace/verify-setup" {
		t.Errorf("--dir = %q", got)
	}
	if got := flagValue(push.Command, "--target"); !strings.HasPrefix(job.Name, "vf-") || got != "frankie-registry.frankie.svc:5000/verifiers/misarescu/frankie" {
		t.Errorf("job %s, --target %q", job.Name, got)
	}
	if flagValue(push.Command, "--mirror") == "" {
		t.Errorf("push = %v; want the verifier image mirrored", push.Command)
	}
}

func TestVerifierSetupTag_M20(t *testing.T) {
	base := testVerifierSetup()
	if !strings.HasPrefix(base.Tag(), "vf-") || base.Tag() != testVerifierSetup().Tag() {
		t.Fatalf("tag %q is not stable", base.Tag())
	}
	changes := map[string]func(*VerifierSetup){
		"the script":           func(v *VerifierSetup) { v.Script = []byte("echo other\n") },
		"the verifier image":   func(v *VerifierSetup) { v.Base = "ghcr.io/misarescu/frankie-verifier:sha-def" },
		"bytes between fields": func(v *VerifierSetup) { v.Base += "echo"; v.Script = v.Script[len("echo"):] },
	}
	for name, change := range changes {
		v := testVerifierSetup()
		change(&v)
		if v.Tag() == base.Tag() {
			t.Errorf("changing %s kept the tag", name)
		}
	}
}

func TestVerifierSetupValidate_M20(t *testing.T) {
	tests := map[string]func(*VerifierSetup){
		"no verifier image": func(v *VerifierSetup) { v.Base = "" },
		"an empty script":   func(v *VerifierSetup) { v.Script = []byte(" \n") },
		"a script too large": func(v *VerifierSetup) {
			v.Script = []byte("#" + strings.Repeat("x", maxVerifierScript))
		},
	}
	for name, mutate := range tests {
		v := testVerifierSetup()
		mutate(&v)
		if err := v.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := testVerifierSetup().Validate(); err != nil {
		t.Errorf("a valid setup: %v", err)
	}
}

// Ensure builds a setup image like any other, recorded by digest.
func TestEnsureVerifierImage_M20(t *testing.T) {
	e, b, _, d := newEnsurer()
	img, err := e.Ensure(context.Background(), "verifiers/misarescu/frankie", testVerifierSetup())
	if err != nil {
		t.Fatal(err)
	}
	if !img.Built || img.Repository != "verifiers/misarescu/frankie" || !strings.HasPrefix(img.Ref, "localhost:30500/verifiers/misarescu/frankie@sha256:") ||
		d["verifiers/misarescu/frankie:"+testVerifierSetup().Tag()] != img.Digest || len(b.builds) != 1 {
		t.Fatalf("image = %+v, recorded %v", img, d)
	}
	again, err := e.Ensure(context.Background(), "verifiers/misarescu/frankie", testVerifierSetup())
	if err != nil || again.Built || again.Ref != img.Ref || len(b.builds) != 1 {
		t.Fatalf("unchanged setup: %+v, %v, builds %d", again, err, len(b.builds))
	}
}

func TestVerifierRepository_M20(t *testing.T) {
	if r, err := VerifierRepository("misarescu/Goodreads-Clone"); err != nil || r != "verifiers/misarescu/goodreads-clone" {
		t.Errorf("VerifierRepository = %q, %v", r, err)
	}
	if _, err := VerifierRepository("not a repo!"); err == nil {
		t.Error("VerifierRepository accepted a name that is no registry repository")
	}
}

// The registry's collection treats verifier images as managed, like the others.
func TestVerifierRepositoryIsManaged_M20(t *testing.T) {
	r, err := VerifierRepository("misarescu/frankie")
	if err != nil {
		t.Fatal(err)
	}
	if !managed(r) {
		t.Errorf("%s is not a managed repository", r)
	}
}
