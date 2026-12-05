package images

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// VerifierSetup is a project's Verify image (M20, D217, D249): the platform's
// verifier image with one layer appended, made by the setup script the project
// keeps in its repository (`verify.image.setup`). It is how a project adds
// what its journeys need, such as a CLI or a test fixture, without a rebuild
// of the browser. The layer is appended the way toolchain layers are (D81), so
// it builds in about a minute. The script runs once, as the agent user, with
// the checked-out file as its only context; it is a shell script.
type VerifierSetup struct {
	// Base is the platform's verifier image as the control plane knows it
	// (agent.verifierImage).
	Base string
	// Script is the setup script's content.
	Script []byte
}

const (
	// maxVerifierScript bounds the script, as a toolchain file is bounded.
	maxVerifierScript = maxFileSize
	// verifierDir is where the script is placed and run. Like the dependency
	// directory it is under /workspace, which a pod's workspace volume hides at
	// run time, so nothing in it is mistaken for the repository.
	verifierDir = "/workspace/verify-setup"
	// verifierScript is the script's name in the build context.
	verifierScript = "setup.sh"
	// verifierVersion changes the image of every project when how the layer is
	// built changes.
	verifierVersion = "verifier-setup/1"
)

// Validate rejects a setup that cannot produce a build.
func (v VerifierSetup) Validate() error {
	var errs []error
	if v.Base == "" {
		errs = append(errs, errors.New("verifier image is required"))
	}
	switch {
	case len(strings.TrimSpace(string(v.Script))) == 0:
		errs = append(errs, errors.New("the setup script is empty"))
	case len(v.Script) > maxVerifierScript:
		errs = append(errs, fmt.Errorf("the setup script is %d bytes, the limit is %d", len(v.Script), maxVerifierScript))
	}
	return errors.Join(errs...)
}

// Hash is the hex SHA-256 of the base image and the script. Fields are
// length-prefixed so moving bytes between them always changes the hash.
func (v VerifierSetup) Hash() string {
	h := sha256.New()
	for _, f := range [][]byte{[]byte(verifierVersion), []byte(v.Base), v.Script} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(f)))
		h.Write(n[:])
		h.Write(f)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Tag implements Spec.
func (v VerifierSetup) Tag() string { return "vf-" + v.Hash()[:32] }

// Recipe implements Spec: the script runs in the verifier image, which is
// mirrored into the cluster's registry once, and everything it changes is the
// layer.
func (v VerifierSetup) Recipe(string) (Recipe, error) {
	if err := v.Validate(); err != nil {
		return Recipe{}, err
	}
	return Recipe{
		Image: v.Base, Base: v.Base, Mirror: mirrorReference(v.Base),
		Dir: verifierDir, Files: map[string][]byte{verifierScript: v.Script},
		Run:       "bash " + verifierScript,
		CreatedBy: "frankie verifier setup",
	}, nil
}

// VerifierRepository maps a factory repo to its registry repository for Verify
// images.
func VerifierRepository(repo string) (string, error) {
	r := "verifiers/" + strings.ToLower(repo)
	if !repositoryRE.MatchString(r) {
		return "", fmt.Errorf("images: repo %q cannot be mapped to a registry repository", repo)
	}
	return r, nil
}
