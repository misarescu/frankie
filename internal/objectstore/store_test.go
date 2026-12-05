package objectstore

import (
	"strings"
	"testing"
)

func TestValidKey(t *testing.T) {
	for _, k := range []string{"a", "verify/9f2c/shot-1.png", "a/b/c.d_e-f", "0/1"} {
		if err := ValidKey(k); err != nil {
			t.Errorf("ValidKey(%q) = %v, want nil", k, err)
		}
	}
	for _, k := range []string{
		"", "/a", "a/", "a//b", ".", "..", "a/../b", "../a", "a/./b", ".hidden", "a/.tmp-1", "A", "a b", "a\\b", "a%2e", "é", "a\x00b",
		strings.Repeat("a", maxKeyLen+1),
	} {
		if err := ValidKey(k); err == nil {
			t.Errorf("ValidKey(%q) = nil, want an error", k)
		}
	}
}

func TestConfigValidate(t *testing.T) {
	good := Config{Kind: KindS3, Endpoint: "https://s3.fr-par.scw.cloud", Region: "fr-par", Bucket: "frankie-evidence-xmischu"}
	for _, c := range []Config{{}, {Kind: KindNone}, {Kind: KindFS, Dir: "/var/lib/frankie/objects"}, good} {
		if err := c.Validate(); err != nil {
			t.Errorf("Validate(%+v) = %v", c, err)
		}
	}
	bad := map[string]Config{
		"unknown kind":   {Kind: "gcs"},
		"fs without dir": {Kind: KindFS},
		"s3 no endpoint": {Kind: KindS3, Region: "r", Bucket: "bucket"},
		"s3 bad scheme":  {Kind: KindS3, Endpoint: "ftp://h", Region: "r", Bucket: "bucket"},
		"s3 with path":   {Kind: KindS3, Endpoint: "https://h/prefix", Region: "r", Bucket: "bucket"},
		"s3 no region":   {Kind: KindS3, Endpoint: "https://h", Bucket: "bucket"},
		"s3 bad bucket":  {Kind: KindS3, Endpoint: "https://h", Region: "r", Bucket: "Bad_Bucket"},
	}
	for name, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("%s: Validate = nil, want an error", name)
		}
	}
}

func TestNew(t *testing.T) {
	for _, kind := range []string{"", KindNone} {
		s, err := New(Config{Kind: kind})
		if err != nil || s != nil {
			t.Errorf("New(kind %q) = %v, %v; want a nil store and no error", kind, s, err)
		}
	}
	s, err := New(Config{Kind: KindFS, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*FS); !ok {
		t.Errorf("fs config built %T", s)
	}
	s3 := Config{Kind: KindS3, Endpoint: "https://s3.fr-par.scw.cloud", Region: "fr-par", Bucket: "frankie-evidence-xmischu"}
	if _, err := New(s3); err == nil || !strings.Contains(err.Error(), "FRANKIE_OBJECTSTORE_ACCESS_KEY") {
		t.Errorf("s3 without keys: err = %v", err)
	}
	s3.AccessKey, s3.SecretKey = "ak", "sk"
	s, err = New(s3)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*S3); !ok {
		t.Errorf("s3 config built %T", s)
	}
}
