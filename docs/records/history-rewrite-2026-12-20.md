# History rewrite, 2026-12-20

`main` was rewritten on 2026-12-20 after an independent disclosure review (owner-approved), so that no past
revision publishes details of the installation Familiar was tested on. The same method as the
[2026-12-13 rewrite](history-rewrite-2026-12-13.md), applied to every commit:

- every Markdown file a commit had is that file as it is after the review's cleanup (or is gone, if the file no
  longer exists), so earlier revisions of the records say no more than the current ones;
- two test fixtures that used real organization and repository names use synthetic ones in every revision;
- commit-message lines that carried operational detail say "(operational detail moved to the private ledger)";
- the author and committer email is the GitHub no-reply address;
- code, manifests, authors' names and dates are unchanged, and every commit is signed again.

Every commit's hash changed. Hashes cited elsewhere (the ledger, image tags such as `x-<hash>`, deploy pins) may
name the old commit. The old-to-new mapping is kept in the maintainers' private records rather than here, so that
this record doesn't point readers to the old revisions; ask a maintainer to resolve an old hash.
