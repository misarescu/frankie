package domain

import "errors"

// ErrFileChanged means a write named a blob or commit version the file no
// longer has: someone changed it since it was read.
var ErrFileChanged = errors.New("file changed since it was read")

// ErrBranchExists means a commit asked for a new branch that already exists.
var ErrBranchExists = errors.New("branch already exists")

// RepoFile is a file of a repository at a ref, with the blob version a write
// must name so that it never overwrites a change it did not see (D117).
type RepoFile struct {
	Content []byte
	BlobSHA string
}

// FileChange is one file of a commit written through the git provider: its
// new content, or its removal (D169).
type FileChange struct {
	Path    string
	Content []byte
	// Delete removes the file; Content is then ignored.
	Delete bool
}

// Commit is one commit of a file's history, newest first in listings.
type Commit struct {
	SHA       string
	Message   string
	ParentSHA string // the first parent; empty for a root commit
}

// ChangedFile is one file of a comparison between two commits.
type ChangedFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"` // added, removed, modified, renamed, copied, changed, unchanged
	Patch            string `json:"patch"`  // empty for binary or very large files
}

// OpenedChangeRequest is a pull or merge request opened on a git provider.
type OpenedChangeRequest struct {
	Number int
	URL    string
	Head   string
}
