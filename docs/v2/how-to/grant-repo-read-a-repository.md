# Grant repo-read a repository

Design sessions read repositories only through [repo-read](../reference/repo-read.md),
and repo-read holds only what its allowlist names. The allowlist is site detail,
kept in your private overlay.

## A public repository

Anyone's: yours, an organisation you work in, or a project you want ideas from.

1. Add a line to the `repo-read-allowlist` patch in your overlay:
   ```
   repo some-org/some-project
   ```
   To allow every public repository of an owner, now and later, use
   `owner some-org` instead. Forks are left out.
2. Apply the ConfigMap, then restart repo-read (it reads the list at start):
   ```sh
   kubectl -n familiar-tools rollout restart deploy/repo-read
   ```
3. Check the repository synced:
   `kubectl -n familiar-tools logs deploy/repo-read | grep some-project`.

No token is needed. Text in a repository you don't control is the most likely
place for an injected instruction. JETHRO treats it as data, and its only way
out is your DM.

## A private repository

1. Make sure a token exists for the repository's owner (below), and that the
   repository is in that token's selection.
2. Add `repo owner/name` to the allowlist, apply it, and restart repo-read, as above.
3. Check the log line says `"private":true`, with no `sync failed` for it.
   A 404 means the token can't see it.

## Make or replace a token

On GitHub: **Settings → Developer settings → Fine-grained tokens → Generate new token**.
- **Resource owner:** you, or the organisation. One token per owner. An
  organisation may need an owner to approve it, and the token is pending until then.
- **Repository access:** "Only select repositories".
- **Permissions:** Contents: read and Metadata: read only.
- **Expiration:** a date. A token with none never trips `RepoReadTokenExpiring`.

Store it with the key named after the owner. The token is never echoed, and
never appears in shell history or a process's arguments:

```zsh
read -rs 'T?token: '; echo
printf 'Authorization: Bearer %s' "$T" | curl -sS -o /dev/null -D - -H @- \
  https://api.github.com/repos/<owner>/<private-repo> | grep -iE '^HTTP|token-expiration'
kubectl -n familiar-tools create secret generic repo-read-github \
  --from-file=<owner>=<(printf %s "$T") --dry-run=client -o yaml \
  | kubectl apply -f -          # replaces every key: include all owners' tokens
unset T
kubectl -n familiar-tools rollout restart deploy/repo-read
```

To change one key and keep the others, patch instead. Use `stringData`, so the
API server does the encoding: GNU `base64` wraps at 76 characters, which puts a
newline inside the JSON and fails as "invalid JSON patch". Tokens contain only
letters, digits and `_`, so they're safe inside a JSON string as they are.

```zsh
kubectl -n familiar-tools patch secret repo-read-github --type merge \
  --patch-file <(printf '{"stringData":{"<owner>":"%s"}}' "$T")
```

Revoke the old token on GitHub once the new one syncs.
