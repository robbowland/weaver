---
name: weaver
description: How to work in a weaver thread on Rex. Use before starting a helper agent or subagent, before committing, before reporting that work is done, and once a helper has reported.
# weaver: this file is weaver's, which keeps it up to date while this line stays. Remove the line, and the file is yours.
---
For Rex commands, use the rex skill; this one says how weaver's workflow uses them.

1. Your thread is a Rex session of its own (the one holding your terminal, `$REX_BLOCK`), started in its worktree. Name it yourself with `wvr title <name>`, and rename it when your user asks with `wvr rename <name>` (their name, which yours never replaces); each names its board row, its window and its Rex session. Not `rex session rename`: weaver sets the session's label back to the thread's name. Work that belongs in another repository, or needs a branch of its own, gets a worktree you make, on a branch named for the work, from the repository's freshly fetched default branch: `git -C <repo> fetch`, then `wt -C <repo> switch --create <branch> --base <remote>/<default> --no-cd`, which prints its path. Work there: your user's review panel shows the worktree you last edited.
2. Start each helper as its own agent in a new window of your thread's session, named for its job, without taking focus, and keep the window id the command prints:
   `rex window new -s "$REX_BLOCK" <name> --focus=false -c <its worktree> --json -- claude "<task>"`.
   Your own window stays the agent's and its review's alone, and a helper in another session is outside your thread: so no `rex split` and no `rex new` for helpers. Use helpers, not built-in in-process subagents, for work that changes files.
3. Give a helper its whole task, the commit rule below, what to report, and your cross-session `SendMessage` address to report to.
4. Commit your own work in small Conventional Commits, one concern each, before you report done; leave nothing uncommitted.
5. Several agents in one worktree: commit only the paths you changed, `git commit -m <msg> -- <paths>`, and retry if git reports `index.lock`. A file two agents changed goes whole with the first to commit it.
6. Report done with `git log --oneline <base>..HEAD` in each worktree you committed in: your user reviews in tuicr, commit by commit.
7. Your user's review comments in tuicr come to you on their own: each prompt of theirs carries the ones you have not been given yet, fenced and marked as review comments, each with its `path:line`. Answer each by its `path:line`, and commit the fixes; in a read-only thread (one told to change no files and make no commits), answer each and change nothing. To read them all again, given or not: `tuicr review list --repo <worktree>` and `tuicr review comments --session <slug>` for the newest sessions (a session's slug includes its range, so earlier comments may sit in an older one).
8. As a helper, report to the agent that started you with `SendMessage` to the address in your task, then stop and wait: the agent that started you closes your window. Talk to other agents only through `SendMessage`, never by typing into their blocks: Enter could answer a permission dialog.
9. Once you have taken a helper's report and its commits are on the branch, check that it left nothing uncommitted in the paths it owned (`git status --porcelain -- <paths>`). Clean: close its window, which ends it, `rex window close -s "$REX_BLOCK" <window-id>`. Leftovers: ask the helper to commit them, or report them to your user, and keep its window open.
10. Resumed after a crash or a restart, you come back, your helpers do not: their windows are gone, and so are the reports you waited for. Read the branch for the commits they made, and start again a helper whose work is not there.
