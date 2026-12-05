# Issues from the board

Why it matters: a person writes work for the factory from the board, and the
factory keeps the git host's issue in step with Frankie's. If this breaks,
nothing new reaches the factory.

## Journey: write an issue, then cancel it

1. Sign in. Open project `stgdum` and its Board.
   Expected: the board shows its lanes; no error message.
2. Write a new issue from the board: type `task`, title
   `Verify journey <UTC date and time>`, a one-line body. Save it.
   Expected: the issue opens (or appears on the board or backlog) with a key
   like `stgdum-<n>` and a link to its GitHub issue.
3. Read the GitHub issue's number from that link and check it with curl
   (see the README).
   Expected: the GitHub issue exists, has the same title and `state` is `open`.
4. On the issue's page, cancel the issue and confirm.
   Expected: the issue shows as canceled.
5. Check the GitHub issue again with curl; allow up to two minutes, polling
   every 15 seconds.
   Expected: `state` is `closed`.

## Journey: find the issue again

1. After the journey above, open search from the sidebar and search for the
   issue's key.
   Expected: the canceled issue is listed; choosing it opens its page.
