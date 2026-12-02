package images

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
)

// Combined is the image an agent step runs in when its issue changes several
// repositories (M15, D164): the platform base image with every member
// repository's toolchain and dependency layers appended in one build, the way
// D81 builds a single image. Gates do not use it; each repository's own image
// serves its own gates.
//
// Every member's tools go into the one mise data directory. mise keeps each
// tool version in its own directory and resolves a shim from the mise.toml
// nearest the working directory, so repositories pinning different versions of
// one tool each get their own, and the repositories' checkouts at
// /workspace/<name> pick theirs.
//
// The image is named by the members' recorded images, not by their files:
// each digest is a build of exactly those files, so the same set of builds
// reuses the image and any rebuilt member changes it.
type Combined struct {
	// Base is the platform base image, like Inputs.Base.
	Base string
	// Members are the repositories whose toolchains the image holds, at least two.
	Members []CombinedMember
}

// CombinedMember is one repository's contribution to a Combined image.
type CombinedMember struct {
	// Repo is the factory repo, e.g. misarescu/Goodreads-Clone.
	Repo string
	// Toolchain is the repo's recorded toolchain image.
	Toolchain Image
	// Dependencies is the repo's recorded dependency image, nil when it
	// declares none.
	Dependencies *Image
	// Files are what the member's directory holds while the build runs: its
	// mise.toml, mise.lock if any, and the declared dependency files.
	Files map[string][]byte
	// Run is the repo's dependency warm-up command; empty without Dependencies.
	Run string
}

// combinedVersion changes the image of every set when how members are laid
// out in the build changes.
const combinedVersion = "combined/1"

// scriptDir holds the members' warm-up commands, beside their directories.
const scriptDir = ".frankie"

// Validate rejects a set that cannot produce a build.
func (c Combined) Validate() error {
	var errs []error
	if c.Base == "" {
		errs = append(errs, errors.New("base image is required"))
	}
	if len(c.Members) < 2 {
		errs = append(errs, fmt.Errorf("a combined image needs at least two repositories, got %d", len(c.Members)))
	}
	seen := map[string]bool{}
	for _, m := range c.Members {
		if seen[m.Repo] {
			errs = append(errs, fmt.Errorf("repository %s is listed twice", m.Repo))
		}
		seen[m.Repo] = true
		errs = append(errs, m.validate()...)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if _, err := contextTar(c.files()); err != nil {
		return err
	}
	return nil
}

func (m CombinedMember) validate() []error {
	var errs []error
	if _, err := Repository(m.Repo); err != nil {
		errs = append(errs, err)
	}
	if !digestRE.MatchString(m.Toolchain.Digest) {
		errs = append(errs, fmt.Errorf("%s: toolchain image %q is not a recorded image", m.Repo, m.Toolchain.Digest))
	}
	if len(m.Files["mise.toml"]) == 0 {
		errs = append(errs, fmt.Errorf("%s: mise.toml is required", m.Repo))
	}
	switch {
	case m.Dependencies == nil && m.Run != "":
		errs = append(errs, fmt.Errorf("%s: a warm-up command without a dependency image", m.Repo))
	case m.Dependencies != nil && !digestRE.MatchString(m.Dependencies.Digest):
		errs = append(errs, fmt.Errorf("%s: dependency image %q is not a recorded image", m.Repo, m.Dependencies.Digest))
	case m.Dependencies != nil && strings.TrimSpace(m.Run) == "":
		errs = append(errs, fmt.Errorf("%s: no warm-up command", m.Repo))
	}
	if len(m.Files) > maxDependencyFiles+2 {
		errs = append(errs, fmt.Errorf("%s: %d files, at most %d", m.Repo, len(m.Files), maxDependencyFiles+2))
	}
	for p := range m.Files {
		if !fs.ValidPath(p) || p == "." {
			errs = append(errs, fmt.Errorf("%s: file %q is not a repo path", m.Repo, p))
		}
	}
	return errs
}

// sorted returns the members by repo, the order everything below uses.
func (c Combined) sorted() []CombinedMember {
	return slices.SortedFunc(slices.Values(c.Members), func(a, b CombinedMember) int { return strings.Compare(a.Repo, b.Repo) })
}

// Hash is the hex SHA-256 of the base and each member's repo and recorded
// image digests, sorted by repo, so the order members are given in does not
// matter. Fields are length-prefixed so moving bytes between them always
// changes the hash.
func (c Combined) Hash() string {
	h := sha256.New()
	write := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	write(combinedVersion)
	write(c.Base)
	for _, m := range c.sorted() {
		write(m.Repo)
		write(m.Toolchain.Digest)
		dep := ""
		if m.Dependencies != nil {
			dep = m.Dependencies.Digest
		}
		write(dep)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Tag implements Spec.
func (c Combined) Tag() string { return "cb-" + c.Hash()[:32] }

// CombinedRepository is the registry repository for the images of one set of
// repos, whatever their builds: each set keeps its own newest few images when
// the registry is collected (D84), rather than one set's churn evicting
// another's.
func CombinedRepository(repos []string) string {
	sorted := slices.Sorted(slices.Values(repos))
	sum := sha256.Sum256([]byte(strings.ToLower(strings.Join(sorted, "\n"))))
	return "combined/" + hex.EncodeToString(sum[:])[:24]
}

// memberDirs names each member's directory in the build, by position in the
// sorted order and the repo's own name: stable for a set, and a safe path
// element whatever the repo's owner is called.
func (c Combined) memberDirs() map[string]string {
	dirs := map[string]string{}
	for i, m := range c.sorted() {
		name := strings.ToLower(m.Repo[strings.LastIndex(m.Repo, "/")+1:])
		dirs[m.Repo] = fmt.Sprintf("m%d-%s", i, name)
	}
	return dirs
}

// files is the build context: every member's files in its own directory under
// the build's directory, and each warm-up command as a script in scriptDir,
// run by Run.
func (c Combined) files() map[string][]byte {
	dirs := c.memberDirs()
	files := map[string][]byte{}
	for _, m := range c.Members {
		for p, b := range m.Files {
			files[dirs[m.Repo]+"/"+p] = b
		}
		if m.Dependencies != nil {
			files[scriptDir+"/"+dirs[m.Repo]+".sh"] = []byte(m.Run)
		}
	}
	return files
}

// Recipe implements Spec: in the base image, each member in turn trusts its
// directory and installs its tools there, then runs its warm-up from the same
// directory, as the single images do; one layer holds all of it. Member
// directories are subshells, so one repo's commands cannot change where
// another's run.
func (c Combined) Recipe(string) (Recipe, error) {
	if err := c.Validate(); err != nil {
		return Recipe{}, err
	}
	dirs := c.memberDirs()
	var run strings.Builder
	run.WriteString("set -e\n")
	// The build runs in the runner image, whose PATH does not hold mise's shims
	// yet (PrependPath sets them in the image it produces): a warm-up such as
	// `bun install` must find the tools the line before it installed, as it does
	// in a dependency image built on its toolchain image.
	fmt.Fprintf(&run, "export PATH=%s/shims:$PATH\n", agentHomeMise)
	for _, m := range c.sorted() {
		fmt.Fprintf(&run, "(cd %s && mise trust && mise install", dirs[m.Repo])
		if m.Dependencies != nil {
			fmt.Fprintf(&run, " && sh ../%s/%s.sh", scriptDir, dirs[m.Repo])
		}
		run.WriteString(")\n")
	}
	repos := slices.Sorted(maps.Keys(dirs))
	return Recipe{
		Image: c.Base, Base: c.Base, Mirror: mirrorReference(c.Base),
		Dir: dependencyDir, Files: c.files(),
		Run: run.String(),
		RunEnv: map[string]string{
			"MISE_DATA_DIR": agentHomeMise, "MISE_CACHE_DIR": "/tmp/mise-cache",
			// A warm-up that runs mise tasks needs its directory trusted; the
			// directories are under /workspace like the checkouts at run time.
			"MISE_TRUSTED_CONFIG_PATHS": "/workspace",
		},
		ImageEnv:    map[string]string{"MISE_DATA_DIR": agentHomeMise, "MISE_TRUSTED_CONFIG_PATHS": "/workspace"},
		PrependPath: agentHomeMise + "/shims",
		CreatedBy:   "frankie combined toolchain: " + strings.Join(repos, ", "),
	}, nil
}
