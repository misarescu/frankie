package gitops_test

import (
	"strings"
	"testing"

	"github.com/misarescu/frankie/internal/drivers/gitops"
	"github.com/misarescu/frankie/internal/drivers/gitopstest"
)

// M7, D117: the driver changes only the image's newTag.
func TestSetImageTag(t *testing.T) {
	got, err := gitops.SetImageTag([]byte(gitopstest.Staging), "ghcr.io/misarescu/goodreads-clone", "sha-1234567")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(gitopstest.Staging, "newTag: sha-a44235f # set by Frankie", "newTag: sha-1234567 # set by Frankie", 1)
	if string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if tag, err := gitops.ImageTag(got, "ghcr.io/misarescu/other"); err != nil || tag != "sha-0000000" {
		t.Errorf("other image = %q, %v", tag, err)
	}

	quoted := "images:\n- name: \"app\"\n  newTag: \"v1\"\n"
	if got, err := gitops.SetImageTag([]byte(quoted), "app", "v2"); err != nil || string(got) != "images:\n- name: \"app\"\n  newTag: \"v2\"\n" {
		t.Errorf("quoted = %q, %v", got, err)
	}
}

func TestSetImageTagRejects(t *testing.T) {
	for name, tt := range map[string]struct{ content, image, tag string }{
		"unknown image": {gitopstest.Staging, "ghcr.io/x/y", "v2"},
		"bad tag":       {gitopstest.Staging, "ghcr.io/misarescu/goodreads-clone", "v2 # x"},
		"empty tag":     {gitopstest.Staging, "ghcr.io/misarescu/goodreads-clone", ""},
		"no newTag":     {"images:\n  - name: app\n    newName: x\n", "app", "v2"},
		"flow style":    {"images: [{name: app, newTag: v1}]\n", "app", "v2"},
		"not yaml":      {"images: [", "app", "v2"},
	} {
		if _, err := gitops.SetImageTag([]byte(tt.content), tt.image, tt.tag); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := gitops.ImageTag([]byte("images:\n  - name: app\n"), "app"); err == nil {
		t.Error("an entry without newTag read as a tag")
	}
}
