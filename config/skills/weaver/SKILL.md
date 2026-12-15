---
name: weaver
description: How to work in a weaver thread on Rex. Use before starting a helper agent or subagent, before committing, before reporting that work is done, once a helper has reported, when your user moves to a new topic, and when your task turns out to be reviewing someone else's work.
# weaver: this file is weaver's, which keeps it up to date while this line stays. Remove the line, and the file is yours.
---
For Rex commands, use the rex skill; this one says how weaver's workflow uses them.

1. Your thread is a Rex session of its own (the one holding your terminal, `$REX_BLOCK`), started in its worktree. Work that belongs in another repository, or needs a branch of its own, gets a worktree you make, on a branch named for the work, from the repository's freshly fetched default branch: `git -C <repo> fetch`, then `wt -C <repo> switch --create <branch> --base <remote>/<default> --no-cd`, which prints its path. Work there: your user's review panel shows the worktree you last edited, never a repository's main checkout other than your thread's own.
2. As the thread's own agent, the one weaver started for it, you name the thread and file it on the board; a helper leaves both to that agent.
   - Name it with `wvr title <name>`, and rename it when your user asks with `wvr rename <name>` (their name, which `wvr title` keeps). Each names its board row, its window and its Rex session. Not `rex session rename`: weaver sets the session's label back to the thread's name.
   - When your user moves the conversation to a new topic (another task, pull request or question, not the next step of this one), name the thread for it with `wvr title --new-topic <name>`, which replaces their name too.
   - Once you know your task is reviewing someone else's work (a pull request, a design, a document), file the thread under the board's REVIEWS with `wvr move reviews`; when a new topic is not a review, file it back under its project with `wvr move project`.
3. Start each helper as its own agent in a new window of your thread's session, named for its job, without taking focus, and keep the window id the command prints:
   `rex window new -s "$REX_BLOCK" <name> --focus=false -c <its worktree> --json -- claude "<task>"`.
   Your own window stays the agent's and its review's alone, and a helper in another session is outside your thread: so no `rex split` and no `rex new` for helpers. Use helpers, not built-in in-process subagents, for work that changes files.
4. Give a helper its whole task, the commit rule below, what to report, and your cross-session `SendMessage` address to report to.
5. Commit your own work in small Conventional Commits, one concern each, before you report done; leave nothing uncommitted.
6. Several agents in one worktree: commit only the paths you changed, `git commit -m <msg> -- <paths>`, and retry if git reports `index.lock`. A file two agents changed goes whole with the first to commit it.
7. Report done with `git log --oneline <base>..HEAD` in each worktree you committed in: your user reviews in tuicr, commit by commit.
8. Your user's review comments in tuicr come to you on their own: each prompt of theirs carries the ones you have not been given yet, fenced and marked as review comments, each with its `path:line`. Answer each by its `path:line`, and commit the fixes; in a read-only thread (one told to change no files and make no commits), answer each and change nothing. To read them all again, given or not: `tuicr review list --repo <worktree>` and `tuicr review comments --session <slug>` for the newest sessions (a session's slug includes its range, so earlier comments may sit in an older one).
9. As a helper, report to the agent that started you with `SendMessage` to the address in your task, then stop and wait: the agent that started you closes your window. Talk to other agents only through `SendMessage`, never by typing into their blocks: Enter could answer a permission dialog.
10. Once you have taken a helper's report and its commits are on the branch, check that it left nothing uncommitted in the paths it owned (`git status --porcelain -- <paths>`). Clean: close its window, which ends it, `rex window close -s "$REX_BLOCK" <window-id>`. Leftovers: ask the helper to commit them, or report them to your user, and keep its window open.
11. Resumed after a crash or a restart, you come back, your helpers do not: their windows are gone, and so are the reports you waited for. Read the branch for the commits they made, and start again a helper whose work is not there.
