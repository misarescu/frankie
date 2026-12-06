package activities

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/misarescu/frankie/internal/domain"
)

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// BranchName is the issue's agent branch: agent/<issue-key>/<slug of the title> (D22).
func BranchName(issueKey, title string) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > 40 {
		slug = strings.TrimRight(slug[:40], "-")
	}
	if slug == "" {
		slug = "change"
	}
	return domain.AgentBranchPrefix(issueKey) + slug
}

// SystemPrompt is appended to the harness's own system prompt.
func SystemPrompt() string {
	return `You are a coding agent in the Frankie software factory, working unattended in a sandbox.
The repository is checked out in the current directory on your own branch.
Make the change the issue asks for, keep it focused, and run the project's tests if you can.
Do not push and do not open pull requests: the factory commits, pushes and opens the pull request when you finish.
If something blocks you, explain it in your final message instead of guessing.`
}

// Prompt is the task given to the agent. continuing means the branch already
// holds an earlier attempt at the issue, which the agent should build on.
func Prompt(in IssueRunInput, branch string, continuing bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Issue %s: %s\n", in.IssueKey, in.Title)
	if in.SourceURL != "" {
		fmt.Fprintf(&b, "Source: %s\n", in.SourceURL)
	}
	writeBranch(&b, in, branch)
	writeFlag(&b, in.Flag)
	writeDependencyModes(&b, in)
	if continuing {
		b.WriteString("The branch already has an earlier attempt at this issue (see git log). " +
			"Review it, keep what is right and fix what is incomplete or failing; the lint and test checks must pass.\n")
	}
	b.WriteString("\n")
	if s := strings.TrimSpace(in.Spec); s != "" {
		b.WriteString(s)
		b.WriteString("\n")
	}
	if len(in.AcceptanceCriteria) > 0 {
		b.WriteString("\nAcceptance criteria:\n")
		for _, c := range in.AcceptanceCriteria {
			fmt.Fprintf(&b, "- %s\n", c)
		}
	}
	b.WriteString("\nWhen you are done, summarize what you changed and how you verified it.")
	return b.String()
}

// maxAnswers bounds how many answered questions a step prompt repeats.
const maxAnswers = 20

// StepPrompt is the task given to an agent step of a workflow definition. The
// role's system prompt says how to work; this says what to work on, limited to
// the step's inputs (docs/spec/03). answers are the issue's answered
// ask-human questions, oldest first: they clarify the issue, so every step
// gets them whatever its inputs (D56).
func StepPrompt(in IssueRunInput, branch string, continuing bool, s AgentStep, answers []domain.Question) string {
	has := func(input string) bool { return slices.Contains(s.Inputs, input) }
	var b strings.Builder
	fmt.Fprintf(&b, "Issue %s: %s\n", in.IssueKey, in.Title)
	if in.SourceURL != "" {
		fmt.Fprintf(&b, "Source: %s\n", in.SourceURL)
	}
	writeBranch(&b, in, branch)
	writeFlag(&b, in.Flag)
	writeDependencyModes(&b, in)
	if continuing {
		b.WriteString("The branch already has earlier work on this issue (see git log). Build on it: keep what is right and fix what is not.\n")
	}
	if len(s.Alongside) > 0 {
		fmt.Fprintf(&b, "Working on this issue at the same time, each on its own branch that is merged with yours: %s.\n", strings.Join(s.Alongside, ", "))
	}
	if has("diff") {
		writeDiff(&b, in, s.Diffs)
	}
	if has("spec") {
		if spec := strings.TrimSpace(in.Spec); spec != "" {
			b.WriteString("\n")
			b.WriteString(spec)
			b.WriteString("\n")
		}
	}
	if has("acceptance_criteria") && len(in.AcceptanceCriteria) > 0 {
		b.WriteString("\nAcceptance criteria:\n")
		for _, c := range in.AcceptanceCriteria {
			fmt.Fprintf(&b, "- %s\n", c)
		}
	}
	writeDependencies(&b, in.Dependencies)
	writeAnswers(&b, answers)
	if f := strings.TrimSpace(in.SpecFeedback); f != "" {
		b.WriteString("\nAn earlier refinement of this issue was sent back. Address this:\n\n")
		b.WriteString(f)
		b.WriteString("\n")
	}
	writePlanContext(&b, in)
	writeTriageCandidates(&b, in)
	if has("findings") && strings.TrimSpace(s.Findings) != "" {
		b.WriteString("\nWhat the investigation of this bug found:\n\n")
		b.WriteString(strings.TrimRight(s.Findings, "\n"))
		b.WriteString("\n")
	}
	if has("feedback") && strings.TrimSpace(s.Feedback) != "" {
		b.WriteString("\nYour previous attempt was sent back. Address every point below:\n\n")
		b.WriteString(strings.TrimRight(s.Feedback, "\n"))
		b.WriteString("\n")
	}
	if s.Contract != "" {
		b.WriteString("\nYour final message must be only the JSON result your instructions describe.")
	} else {
		b.WriteString("\nWhen you are done, summarize what you did and how you verified it.")
	}
	return b.String()
}

// writeTriageCandidates lists the workflows triage picks from, each with its
// description (D270). The instructions are here, not only in the triage role's
// prompt, so a project's own triage role carries them too.
func writeTriageCandidates(b *strings.Builder, in IssueRunInput) {
	if len(in.TriageCandidates) == 0 {
		return
	}
	b.WriteString("\nPick the workflow this issue runs, from these candidates (name: what it suits):\n")
	for _, c := range in.TriageCandidates {
		fmt.Fprintf(b, "- %s: %s\n", c.Name, strings.Join(strings.Fields(c.Description), " "))
	}
	b.WriteString("Answer with the name of exactly one of them and the reason you chose it.\n")
}

// writePlanContext tells the planner what the issue already has and what a
// person said about its last breakdown (D178).
func writePlanContext(b *strings.Builder, in IssueRunInput) {
	writeSplitTask(b, in)
	if len(in.Children) > 0 {
		b.WriteString("\nThe issue already has these sub-issues. Plan what is missing; do not repeat them:\n")
		for _, c := range in.Children {
			fmt.Fprintf(b, "- %s (%s, %s): %s\n", c.Key, c.Type, strings.ReplaceAll(c.Status, "_", " "), strings.TrimSpace(c.Title))
		}
	}
	if f := strings.TrimSpace(in.PlanFeedback); f != "" {
		noun, of := "breakdown", "issue"
		if len(in.SplitRepos) > 0 {
			noun, of = "split", "issue"
		}
		b.WriteString("\nAn earlier " + noun + " of this " + of + " was sent back. Address this:\n\n")
		b.WriteString(f)
		b.WriteString("\n")
		if prev := strings.TrimSpace(in.PlanPrevious); prev != "" {
			b.WriteString("\nThe " + noun + " that was sent back, which you may keep in part:\n\n")
			b.WriteString(prev)
			b.WriteString("\n")
		}
	}
}

// writeSplitTask turns the planner's task from breaking an issue down into
// splitting it across the project's repositories (D198). The instructions
// are here, not only in the planner's prompt, so a project's own planner role
// carries them too; the result is still the `issue-breakdown` contract.
func writeSplitTask(b *strings.Builder, in IssueRunInput) {
	if len(in.SplitRepos) == 0 {
		return
	}
	b.WriteString("\nThis is not an issue to break down. It is an issue whose work spans several of the project's repositories. Split it into one sub-issue per repository that needs a change, and answer with the same JSON, as follows.\n")
	b.WriteString("The project's repositories (the one checked out here is the first; you can read only that one, so rely on the issue and on what it says about the others):\n")
	for _, r := range in.SplitRepos {
		fmt.Fprintf(b, "- %s\n", r)
	}
	b.WriteString("- Every item is a `task` with no `parent` and no `blocked_by`, and has a `repository`: one of the names above, at most one item per repository, and only for a repository that needs a change. Give each a `title` and a `body` that says what to change there.\n")
	b.WriteString("- `contract` on each item: what its part provides to or expects from the other parts (a message, an endpoint, a version or a setting), in the same words in every item that shares it.\n")
	b.WriteString("- `edges`: for each dependency between two items, `{\"from\": <the id that comes first>, \"to\": <the id that waits for it>, \"mode\": \"together\" or \"released\"}`. Use `together` when both are merged as one change set; use `released` when `to` needs `from` released and published first, as a library or a protobuf package that `to` then moves to the new version. Leave out pairs that do not depend on each other; edges must not form a cycle.\n")
	b.WriteString("- Do not write `Repo:` lines or the contract section in a `body`; they are added when the split is approved.\n")
}

// writeBranch names the agent's branch and what it is based on. An issue
// across several repositories (M15, D175) has the same branch in each, based on
// each one's own base branch.
func writeBranch(b *strings.Builder, in IssueRunInput, branch string) {
	if len(in.Repos) < 2 {
		fmt.Fprintf(b, "Your branch: %s (based on %s)\n", branch, in.BaseBranch)
		return
	}
	fmt.Fprintf(b, "Your branch: %s, in every repository directory, each based on its own base branch:", branch)
	for i, dir := range RepoDirs(in.Repos) {
		sep := ","
		if i == 0 {
			sep = ""
		}
		fmt.Fprintf(b, "%s %s (based on %s)", sep, dir, in.Repos[i].BaseBranch)
	}
	b.WriteString("\n")
}

// writeDiff tells the agent where the change so far is. In several
// repositories a reviewer, who cannot run git in each directory, is given
// each repository's diff instead (AgentStep.Diffs).
func writeDiff(b *strings.Builder, in IssueRunInput, diffs []RepoDiff) {
	if len(in.Repos) < 2 {
		fmt.Fprintf(b, "The change so far is `git diff origin/%s...HEAD`.\n", in.BaseBranch)
		return
	}
	if len(diffs) == 0 {
		b.WriteString("The change so far, in each repository directory, is `git diff origin/<its base branch>...HEAD`:")
		for i, dir := range RepoDirs(in.Repos) {
			fmt.Fprintf(b, " %s: `git diff origin/%s...HEAD`;", dir, in.Repos[i].BaseBranch)
		}
		b.WriteString("\n")
		return
	}
	b.WriteString("The change so far, repository by repository (a repository not listed is unchanged):\n")
	for _, d := range diffs {
		fmt.Fprintf(b, "\n### %s (%s, against %s)\n\n```diff\n%s```\n", d.Dir, d.Repo, d.BaseBranch, d.Diff)
		if d.Cut {
			fmt.Fprintf(b, "Part of this diff is not shown; read the files in the `%s` directory for the rest.\n", d.Dir)
		}
	}
}

// writeFlag names the issue's feature flag (D159): the change ships behind it.
func writeFlag(b *strings.Builder, flag string) {
	if flag != "" {
		fmt.Fprintf(b, "Feature flag: %s (the change ships behind this flag)\n", flag)
	}
}

// writeDependencyModes tells the coder what a change set across issues and the
// releases it waited for ask of it (D199): who it merges together with, and the
// version of each released dependency to move to.
func writeDependencyModes(b *strings.Builder, in IssueRunInput) {
	if j := in.Joint; j != nil && len(j.Partners) > 0 {
		var partners []string
		for _, p := range j.Partners {
			partners = append(partners, fmt.Sprintf("%s (%s)", p.Key, p.Repo))
		}
		fmt.Fprintf(b, "This change is one part of a change set across repositories: it merges together with %s, "+
			"and none of them merges until every part has passed its checks. Keep to the contract the issue states between the parts.\n",
			strings.Join(partners, ", "))
	}
	if len(in.Released) == 0 {
		return
	}
	b.WriteString("This issue waited for the release of the changes below, which are released now. Move this change to what each came out as: " +
		"update the module, package or schema version this repository depends on (go.mod, package.json, a lock file, a buf or proto dependency, whatever it uses) " +
		"to that version, and make the build and the tests pass against it.\n")
	for _, r := range in.Released {
		switch {
		case r.Repo != "" && r.Version != "":
			fmt.Fprintf(b, "- %s (%s): %s is released as %s (commit %s)\n", r.Key, strings.TrimSpace(r.Title), r.Repo, r.Version, r.SHA)
		case r.Repo != "":
			fmt.Fprintf(b, "- %s (%s): %s has no version of this change; its merged commit is %s\n", r.Key, strings.TrimSpace(r.Title), r.Repo, r.SHA)
		default:
			fmt.Fprintf(b, "- %s (%s)\n", r.Key, strings.TrimSpace(r.Title))
		}
	}
}

// writeDependencies tells the refiner what the issue builds on (M5.1): each
// dependency's status, change requests and spec. A dependency that is not on the
// base branch yet may already have its code on its branch, which the agent can
// read, so the spec need not call the issue blocked.
func writeDependencies(b *strings.Builder, deps []IssueDependency) {
	if len(deps) == 0 {
		return
	}
	b.WriteString("\nThis issue depends on the issues below; it starts only once they are merged. Write the spec against what they deliver. " +
		"Where one is not merged yet, read its change on its branch (`git fetch origin <branch>`, then `git diff HEAD...FETCH_HEAD`) " +
		"rather than calling this issue blocked because that work is not on the base branch yet.\n")
	for _, d := range deps {
		fmt.Fprintf(b, "\n%s: %s (%s)\n", d.Key, strings.TrimSpace(d.Title), strings.ReplaceAll(d.Status, "_", " "))
		for _, c := range d.ChangeRequests {
			fmt.Fprintf(b, "Change request %s (%s), branch %s\n", c.URL, c.Status, c.Branch)
		}
		if spec := strings.TrimSpace(d.Spec); spec != "" {
			b.WriteString(spec)
			b.WriteString("\n")
		}
	}
}

// writeAnswers adds what people answered about the issue, the latest
// maxAnswers of it, as part of the issue.
func writeAnswers(b *strings.Builder, answers []domain.Question) {
	if len(answers) == 0 {
		return
	}
	if len(answers) > maxAnswers {
		answers = answers[len(answers)-maxAnswers:]
	}
	b.WriteString("\nPeople answered these questions about this issue while agents worked on it. " +
		"The answers are part of the issue and were decided by a person: follow them, do not ask them again, " +
		"and do not treat a choice they settle as an unapproved decision.\n")
	for _, q := range answers {
		fmt.Fprintf(b, "\nQ: %s\nA: %s\n", strings.TrimSpace(q.Text), strings.TrimSpace(q.Answer))
	}
}

// PRBody describes the change for reviewers; findings is what the run's
// investigation found, if it had one (D94).
func PRBody(in IssueRunInput, s SessionResult, findings string) string {
	var b strings.Builder
	if in.SourceNumber > 0 {
		fmt.Fprintf(&b, "Closes #%d\n\n", in.SourceNumber)
	}
	fmt.Fprintf(&b, "Implemented by a Frankie agent for issue **%s**.\n\n", in.IssueKey)
	if in.TrackerKey != "" {
		// No magic word: Frankie completes the issue itself (D233).
		fmt.Fprintf(&b, "Tracker issue: %s\n\n", in.TrackerKey)
	}
	if f := strings.TrimSpace(findings); f != "" {
		b.WriteString("### What the investigation found\n\n")
		b.WriteString(f)
		b.WriteString("\n\n")
	}
	if r := strings.TrimSpace(s.Result); r != "" {
		b.WriteString("### Agent summary\n\n")
		b.WriteString(r)
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "Commit: `%s`\n", s.CommitSHA)
	return b.String()
}
