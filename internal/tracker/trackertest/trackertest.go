// Package trackertest has the pieces tests share to stand in for a project's
// tracker: Base, which a fake embeds and overrides, and Resolver.
package trackertest

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/tracker"
)

// ErrNotFaked is what a Base method a test did not override returns.
var ErrNotFaked = errors.New("trackertest: method not faked")

// Base is a git host tracker whose calls all fail with ErrNotFaked; a fake
// embeds it and defines the calls its test makes.
type Base struct {
	// ScopeName is the tracker's scope.
	ScopeName string
	// Caps is what Capabilities reports.
	Caps tracker.Capabilities
}

var _ tracker.Tracker = Base{}

func (b Base) Kind() tracker.Kind                 { return tracker.KindGitHub }
func (b Base) Capabilities() tracker.Capabilities { return b.Caps }
func (b Base) Scope() string                      { return b.ScopeName }

func (Base) List(context.Context, tracker.Query) ([]domain.ExternalIssue, error) {
	return nil, ErrNotFaked
}

func (Base) Children(context.Context, domain.ExternalIssue) ([]domain.ExternalIssue, error) {
	return nil, ErrNotFaked
}

func (Base) BlockedBy(context.Context, domain.ExternalIssue) ([]domain.ExternalIssue, error) {
	return nil, ErrNotFaked
}

func (Base) Get(context.Context, string) (domain.ExternalIssue, error) {
	return domain.ExternalIssue{}, ErrNotFaked
}

func (Base) UpdateStatus(context.Context, string, domain.IssueStatus) error { return ErrNotFaked }
func (Base) Comment(context.Context, string, string) error                  { return ErrNotFaked }

func (Base) CreateIssue(context.Context, domain.NewExternalIssue) (domain.ExternalIssue, error) {
	return domain.ExternalIssue{}, ErrNotFaked
}

func (Base) UpdateIssueBody(context.Context, string, string, time.Time) (domain.ExternalIssue, error) {
	return domain.ExternalIssue{}, ErrNotFaked
}

// Resolver gives every project the same tracker.
type Resolver struct{ Tracker tracker.Tracker }

var _ tracker.Resolver = Resolver{}

// ForProject returns the tracker.
func (r Resolver) ForProject(context.Context, uuid.UUID) (tracker.Tracker, error) {
	return r.Tracker, nil
}
