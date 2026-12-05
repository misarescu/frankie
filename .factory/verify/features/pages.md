# Pages load

Why it matters: an operator reads the factory's state from these pages; a
page that fails to load or shows an error hides the factory's state.

## Journey: walk the project's pages

1. Sign in. Open project `stgdum`. Visit Board, Backlog, Queue, Releases and
   Verify in turn.
   Expected: each page loads with its heading and no error message; empty
   states say what is missing rather than showing a blank page.
2. Open the approvals inbox.
   Expected: it loads; do not act on anything in it.
3. Open Settings and its Account page.
   Expected: the account shows the signed-in user.

## Journey: phone width

1. Resize the browser to 390x844 and open the Board.
   Expected: the page fits the width without horizontal scrolling and the bar
   at the foot of the screen is visible.
