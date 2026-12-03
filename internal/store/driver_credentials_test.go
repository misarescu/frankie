package store

import (
	"bytes"
	"errors"
	"testing"
)

func TestDriverCredentialCRUD(t *testing.T) { // M17, D207
	ctx := t.Context()
	s := newTestStore(t)

	argo, err := s.CreateDriverCredential(ctx, NewDriverCredential{Name: "stage-argocd", Kind: "argocd", Endpoint: "http://argocd.stages.svc",
		SealedSecret: []byte("sealed-1"), SecretHint: "••••abcd", By: "mihai"})
	if err != nil {
		t.Fatalf("CreateDriverCredential: %v", err)
	}
	if argo.CreatedBy != "mihai" || argo.UpdatedBy != "mihai" || argo.Username != "" || !bytes.Equal(argo.SealedSecret, []byte("sealed-1")) {
		t.Fatalf("created = %+v", argo)
	}
	reg, err := s.CreateDriverCredential(ctx, NewDriverCredential{Name: "ghcr", Kind: "oci-registry", Endpoint: "ghcr.io", Username: "bot",
		SealedSecret: []byte("sealed-2"), SecretHint: "••••wxyz", By: "mihai"})
	if err != nil {
		t.Fatal(err)
	}

	list, err := s.ListDriverCredentials(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "ghcr" || list[1].Name != "stage-argocd" {
		t.Fatalf("list = %+v, %v (want by name)", list, err)
	}
	byName, err := s.GetDriverCredentialByName(ctx, "ghcr")
	if err != nil || byName.ID != reg.ID || byName.Username != "bot" {
		t.Fatalf("by name = %+v, %v", byName, err)
	}
	if _, err := s.GetDriverCredentialByName(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing name err = %v, want ErrNotFound", err)
	}

	if _, err := s.CreateDriverCredential(ctx, NewDriverCredential{Name: "ghcr", Kind: "oci-registry", Endpoint: "x.io", Username: "u", SealedSecret: []byte("s")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name err = %v, want ErrConflict", err)
	}
	if _, err := s.CreateDriverCredential(ctx, NewDriverCredential{Name: "bad", Kind: "ssh", Endpoint: "x", SealedSecret: []byte("s")}); err == nil {
		t.Fatal("unknown kind was stored")
	}
	if _, err := s.CreateDriverCredential(ctx, NewDriverCredential{Name: "Bad Name", Kind: "argocd", Endpoint: "http://x", SealedSecret: []byte("s")}); err == nil {
		t.Fatal("a name that is not a lowercase slug was stored")
	}

	// An update without a secret keeps the stored secret and its hint.
	kept, err := s.UpdateDriverCredential(ctx, UpdateDriverCredential{ID: reg.ID, Endpoint: "registry.example.com:5000", Username: "bot2", By: "ana"})
	if err != nil {
		t.Fatal(err)
	}
	if kept.Endpoint != "registry.example.com:5000" || kept.Username != "bot2" || kept.UpdatedBy != "ana" || kept.CreatedBy != "mihai" ||
		!bytes.Equal(kept.SealedSecret, []byte("sealed-2")) || kept.SecretHint != "••••wxyz" || kept.Kind != "oci-registry" {
		t.Fatalf("kept = %+v", kept)
	}
	rot, err := s.UpdateDriverCredential(ctx, UpdateDriverCredential{ID: reg.ID, Endpoint: kept.Endpoint, Username: kept.Username,
		SealedSecret: []byte("sealed-3"), SecretHint: "••••1234", By: "ana"})
	if err != nil || !bytes.Equal(rot.SealedSecret, []byte("sealed-3")) || rot.SecretHint != "••••1234" {
		t.Fatalf("rotated = %+v, %v", rot, err)
	}

	if err := s.DeleteDriverCredential(ctx, argo.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDriverCredential(ctx, argo.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetDriverCredential(ctx, argo.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete err = %v", err)
	}
}
