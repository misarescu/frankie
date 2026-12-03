package argocd

import (
	"encoding/json"
	"strings"
	"testing"
)

const goodConfig = `{"credential":"argocd-stg","application":"goodreads-stg","repo":"misarescu/Goodreads-CD",
 "path":"apps/goodreads/staging/kustomization.yaml","image":"ghcr.io/misarescu/goodreads-clone"}`

// M17, D208.
func TestParseConfig(t *testing.T) {
	c, err := parseConfig(json.RawMessage(goodConfig))
	if err != nil {
		t.Fatal(err)
	}
	if c.Branch != "main" || c.Tag != "sha-{short}" || c.Application != "goodreads-stg" || c.Credential != "argocd-stg" {
		t.Errorf("config = %+v", c)
	}
	bad := map[string]string{
		"unknown field":   strings.Replace(goodConfig, `"image"`, `"versionURL":"http://x","image"`, 1),
		"no credential":   strings.Replace(goodConfig, `"credential":"argocd-stg",`, "", 1),
		"no application":  strings.Replace(goodConfig, `"application":"goodreads-stg",`, "", 1),
		"bad application": strings.Replace(goodConfig, `"goodreads-stg"`, `"Goodreads/Stg"`, 1),
		"bad repo":        strings.Replace(goodConfig, "misarescu/Goodreads-CD", "nope", 1),
		"bad path":        strings.Replace(goodConfig, "kustomization.yaml", "kustomization.json", 1),
		"no image":        strings.Replace(goodConfig, `"image":"ghcr.io/misarescu/goodreads-clone"`, `"image":""`, 1),
		"bad tag":         strings.Replace(goodConfig, `"image"`, `"tag":"fixed","image"`, 1),
	}
	for name, cfg := range bad {
		if _, err := parseConfig(json.RawMessage(cfg)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
