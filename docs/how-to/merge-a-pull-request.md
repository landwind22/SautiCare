# How to merge a pull request

**Type:** How-to (Diátaxis) · **Decision:** [ADR-0042](../adr/ADR-0042-fail-closed-merge-gate.md) · **Tool:** `tools/mergegate`

Merge every pull request into `main` through the merge gate. The gate is the merge procedure; `main`'s ruleset is what GitHub enforces. The ruleset requires the CI pipeline's checks and resolved review threads on every merge path, but a merge from GitHub's web page or a plain `gh pr merge` skips the gate's own checks: CodeRabbit's review of the head, the quiet window, the thread verdicts, the deferrals and `main`'s CI. A PR is mergeable once the CI pipeline passes and every CodeRabbit comment is resolved (owner decision O-1, 2026-11-14). No human review or approval is needed. Code-owner review is not enforced, by the owner's decision O-1. The gate prints a WARNING when a high-stakes path changes, and reads every changed file for it; that warning does not block while O-1 and O-2 bind. When CodeRabbit has not reviewed the head, for example because its quota is spent, the PR merges if somebody asked for that review at least 30 minutes ago and GitHub reports the PR mergeable (owner decision O-2, 2026-11-15, and [ADR-0074](../adr/ADR-0074-no-unreviewed-merge-without-a-request.md)). The gate refuses whenever it cannot read an answer, so a refusal is normal. Read it, deal with it, and run the gate again.

## Before you start

- `gh` is signed in with write access to the repository.
- The PR's CI has finished.
- CodeRabbit has reviewed the last commit. It starts some reviews by itself, but not every one, and it pauses on a branch that gets many pushes. So once CI has started, post a comment on the PR with only `@coderabbitai review` in it, and again after each push. Without that request, the gate refuses a commit that CodeRabbit has not reviewed ([ADR-0074](../adr/ADR-0074-no-unreviewed-merge-without-a-request.md)). If CodeRabbit does not answer the request, the gate can merge after 30 minutes (owner decision O-2).
- You have answered every CodeRabbit comment *in its thread*. Never resolve a thread by hand to get past the gate.
- Do not post `@coderabbitai resolve` and do not submit a review as the owner. The gate posts the resolve command itself, and only once every thread verdict is clean.

## 1. Dry run

```bash
python3 -m tools.mergegate --repo landwind22/SautiCare <PR> --dry-run
```

The dry run reads everything and writes nothing. It prints one line per gate that passed, then either `would merge #<PR> at <sha>` or `mergegate: REFUSED: <reason>`.

- A `WARNING` line names a check outside the CI pipeline that failed or is pending, for example GitGuardian. It does not block. Read it anyway: real secrets are blocked by the required job `secret scan (full history)`.
- `WARNING: CodeRabbit has not reviewed the head <sha> (…, asked at …); merging under owner decision O-2 because GitHub reports the PR mergeable` means that CodeRabbit never reviewed the PR, or reviewed only an older commit. The gate merges anyway because GitHub reports the PR `CLEAN` or `UNSTABLE` (only a check outside the CI pipeline failed or is pending), somebody asked for its review at least 30 minutes ago, CodeRabbit has been quiet for 30 minutes, every thread is settled and every required check passed. The merge commit records the same line. If you would rather have CodeRabbit's review of the head, post `@coderabbitai review` once its limit resets, and run the gate after it has reviewed.
- `GitHub reports the PR BLOCKED: under owner decision O-2 the gate would merge only if GitHub then reports it CLEAN or UNSTABLE …` means the same, except that GitHub reports `BLOCKED`. That is expected while CodeRabbit requests changes or a settled thread is unresolved, and the real run clears both before it reads the state again.
- `CodeRabbit still requests changes: would post …` means that every thread verdict is clean but CodeRabbit's latest decisive review still requests changes. The real run posts the command, waits up to 15 minutes for CodeRabbit's approval, checks the head, the checks and the threads again, and merges.

## 2. Act on each refusal

| Refusal says | Do this |
|---|---|
| a required check failed, is pending or is missing | wait for CI, or fix the cause and push |
| the ruleset no longer requires … | stop: someone weakened `main`'s protection. Tell the owner. |
| `main`'s CI is red | fix `main` first |
| CodeRabbit has not reviewed the head …, and nobody has asked it to since the push | post `@coderabbitai review` as a new comment, with nothing else in it, and re-run after the review. Do not edit an older comment: the gate ignores edited ones. If you have asked already, the request is older than the newest GitHub Actions check suite for the head, for example because the PR was closed and reopened. Ask again. |
| CodeRabbit has not reviewed the head …, asked … s ago; wait until CodeRabbit has had 30 minutes to review | wait, then re-run. CodeRabbit may be reviewing it. |
| CodeRabbit has not reviewed the head …, and GitHub reports the PR `<state>`, not CLEAN or UNSTABLE (owner decision O-2) | `BEHIND`: update the branch from `main` and wait for CI. `DIRTY`: resolve the conflicts. `BLOCKED`: something that the gate cannot clear blocks the merge; read the PR page. `UNKNOWN` or no state: re-run. Or wait for CodeRabbit's review of the head: post `@coderabbitai review` once its limit resets. |
| CodeRabbit was active inside the quiet window | wait 30 minutes after its last comment |
| a thread is open | read CodeRabbit's last word in that thread. Fix the code, or answer with your reasoning, in the thread. Then wait for its verdict. |
| CodeRabbit did not approve within 900 s of `@coderabbitai resolve` | read CodeRabbit's latest comments on the PR, answer them in their threads, and re-run |
| CodeRabbit requests changes again after `@coderabbitai resolve` | read its latest review, deal with it, and re-run after the quiet window |
| the head moved during the run | re-run |

**When CodeRabbit agrees that nothing more is needed in this PR but the remaining work is real** (for example, evidence that needs a staging environment):
1. open an issue for that work;
2. say so in the thread;
3. defer the thread explicitly:

```bash
python3 -m tools.mergegate --repo landwind22/SautiCare <PR> --dry-run --defer <COMMENT_ID>=<ISSUE>
```

`COMMENT_ID` is the number in the thread's `discussion_r…` link. The gate accepts a deferral only to an open issue, and only when CodeRabbit's own last word in the thread says that no further change is needed in this PR, for example `I do not see another code or plan change needed in this PR`, and no sentence of that reply objects to the merge: none opens with "However" or "But", and none asks for a change before the merge or in this PR. The merge commit records it.

**When CodeRabbit has resolved a thread itself but the gate still reads it as open.** The gate settles a reply automatically only when the whole reply is a concession. CodeRabbit often adds neutral detail ("the tests are planned; I did not run them") and ends with its own "Review thread resolved.". It also writes that line under a new defect, though, so the line settles nothing by itself. Read CodeRabbit's last reply:
- If it raises nothing new, or you have already fixed what it asked, accept the thread:

  ```bash
  python3 -m tools.mergegate --repo landwind22/SautiCare <PR> --dry-run --accept <COMMENT_ID>
  ```

  The gate accepts it only if CodeRabbit has the last word and that reply ends with its own resolution line. The merge commit records the acceptance with the reply's link, its time and CodeRabbit's words. If CodeRabbit adds or edits a reply in that thread while the gate runs, the acceptance no longer applies and the gate refuses: read the new reply, then run the gate again.
- If it states a new defect, fix it and reply in the thread. Do not accept it.

## 3. Merge

Run the gate without `--dry-run`. Nobody approves the PR first (owner decision O-1):

```bash
python3 -m tools.mergegate --repo landwind22/SautiCare <PR>
```

If you deferred or accepted a thread in the dry run, give every `--defer` and `--accept` argument again. The dry run recorded nothing, so without them the gate refuses those threads:

```bash
python3 -m tools.mergegate --repo landwind22/SautiCare <PR> --defer <COMMENT_ID>=<ISSUE> --accept <COMMENT_ID>
```

| Exit code | Meaning |
|---|---|
| 0 | merged, and `main`'s CI passed on the merge commit |
| 2 | refused; nothing merged. After a failed merge command, this means that GitHub reports the PR still open. |
| 3 | merged, but `main`'s CI on the merge commit failed or could not be confirmed. Treat `main` as broken until it is green. `MAY HAVE MERGED` means that the merge command failed and the PR's state could not be read: check the PR on GitHub before you run the gate again. |

## Bring the first repository level

The project was at [mpairwe7/SautiCare](https://github.com/mpairwe7/SautiCare) before it [moved](../reference/design-changes.md#the-repository-moved-on-28-december-2026). That repository gets every change too. CI does not run there, so a change is reviewed and tested here first.

You need an account that is an administrator of the first repository. In the commands, this repository is the remote `origin` and the first one is `mpairwe7`. `<sha>` is always the full commit ID, of 40 characters. **From step 1 to step 4, nobody pushes to the pull request here.**

1. Run the dry run here until it says `would merge #<PR> at …`. Do not merge yet. Then read the full commit ID. It must begin with the short one that the dry run printed. If it does not, somebody has pushed: do the dry run again.

   ```bash
   gh pr view <PR> --repo landwind22/SautiCare --json headRefOid --jq .headRefOid
   ```

2. Push that commit to the first repository, and open a pull request there. Post a comment on it with only `@coderabbitai review` in it, and wait until CodeRabbit has finished. It can find something new there. Then fix it here and start again at step 1. Go on only when CodeRabbit has finished and none of its comments is open there. If it ends without a review, ask once more. If there is still none, you can go on: the owner's rule is that no comment of CodeRabbit is open in either repository, and that the commit passed CI here.

   ```bash
   git fetch origin refs/pull/<PR>/head
   git push mpairwe7 <sha>:refs/heads/feat/<name>
   ```

3. Merge it there. The rules of that `main` require checks that cannot pass there, so an administrator merges past them. Do this only for the commit that passed every required check here:

   ```bash
   gh pr merge <PR there> --repo mpairwe7/SautiCare --merge --admin --match-head-commit <sha>
   ```

4. Read the full commit ID here again, as in step 1. If it is still `<sha>`, merge [here, through the gate](#3-merge). If it is not, start again at step 1.
5. Compare the two. This command must print nothing:

   ```bash
   git fetch origin main && git fetch mpairwe7 main && git diff --stat origin/main mpairwe7/main
   ```

If the gate refuses in step 4, the first repository has a change that this one lacks. Merge nothing else until the two are level. If the change needs a fix, add a commit to the same branch and start again at step 1. Do not rewrite the branch, because the first repository has its commits already. To take something out, add a commit that reverts it.

If step 5 still shows a difference, give the first repository the files of this `main`, which are reviewed and tested. This command makes a commit with them and pushes it. It changes no branch and no file in your clone.

```bash
sha=$(git commit-tree -p mpairwe7/main -p origin/main -m "Same files as main of landwind22/SautiCare" 'origin/main^{tree}') &&
  git push mpairwe7 "$sha:refs/heads/feat/level" && echo "$sha"
```

Open a pull request there for the branch `feat/level`. Merge it as in step 3, with the commit ID that the command printed as `<sha>`, and repeat step 5.

When the two are level, the files are the same and the last commit is not: each repository makes its own merge commit. You cannot push the `main` of the first repository to this one, because the rules here accept a change only through a pull request and let nobody past them. Before the next change, merge both `main` branches into its branch. The commit that CI tests then has the files that both repositories get.

## Adding a CI job

1. Add the job to `.github/workflows/ci.yml` and its name to `tools/mergegate/required_checks.txt` in the same pull request. `test_required_checks_match_the_ci_jobs` fails if the two disagree.
2. The ruleset is a GitHub setting, not a file, so the pull request cannot change it. Once the job has passed on the pull request, ask an administrator to add it to the ruleset "main protection" as a required check. Do this before the merge: the gate refuses while the ruleset does not require every name in `required_checks.txt`.
3. Run the gate. Other open pull requests then need the job too, and they get it when they update from `main`, as the ruleset's up-to-date rule already requires.
