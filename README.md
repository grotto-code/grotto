# grotto

A small gh-like CLI for git repos that have no server. Pull requests, comments and activity live as git refs inside the repo itself, so they travel with every push and fetch. It is built for Grotto: repos mirrored to Google Drive with git-remote-gcrypt over rclone, where Google only ever stores GPG ciphertext. It also works with any plain git remote.

## Install

```bash
go build -o grotto . && install -m 755 grotto ~/.local/bin/
```

For real use you need git-remote-gcrypt, rclone with a Google Drive remote, and a GPG key (RSA; avoid P-256 and other ECC). The rclone remote name comes from `GROTTO_REMOTE` (default `gdrive`). Repos live under `<remote>:Grotto/git/<name>`.

## Commands

```
grotto repo list                      # rclone lsf --dirs-only <remote>:Grotto/git
grotto push [branch...]               # push with progress; asks to rebase, force or abort if Drive has newer commits
grotto encrypt [name]                 # set up this repo for Grotto: RSA-4096 GPG key, encrypted origin, LFS; pushes nothing
grotto repo create <name>             # add origin gcrypt::rclone://<remote>:Grotto/git/<name>, push branches + refs/grotto/*
grotto clone <repo> [dir]             # clone; a repo containing :: or :// is used as the URL as-is
grotto lfs init                       # route this repo's Git LFS objects through grotto (see below)
grotto migrate <vault mount> [--yes]  # encrypt My Drive into a vault unlocked in desktop Cryptomator (see below)
grotto pr create --base main --head feat --title "..." [--body "..."]
grotto pr list [--state open|merged|closed|all]
grotto pr view <id>
grotto pr comment <id> -m "..."
grotto pr merge <id>                  # local git merge --no-ff head into base, records a merge event
grotto pr close <id>
grotto log [-n 30]                    # PR events and branch tips, newest first
grotto sync                           # fetch, merge PR logs, fast-forward branches, push
grotto mirror <remote or url>         # push branches and tags to GitHub or Codeberg, plus PRs and activity as Markdown on branch grotto-activity
```

## Large files (Git LFS)

gcrypt does not carry Git LFS objects, so grotto ships a git-lfs standalone transfer agent (`grotto lfs-agent`, run by git-lfs). It stores each object with rclone at `<GROTTO_LFS_REMOTE>:<repo>/<oid[0:2]>/<oid[2:4]>/<oid>`, where `<repo>` is the last part of the origin URL.

Set `GROTTO_LFS_REMOTE` to an rclone `crypt` remote that wraps your Drive remote, so Drive only stores ciphertext. grotto refuses to transfer while it is unset.

```bash
grotto lfs init                       # once per repo: sets lfs.standalonetransferagent and installs the LFS hooks
git lfs track "*.safetensors"
git add .gitattributes model.safetensors && git commit -m "Add weights" && git push
```

`grotto clone` configures the agent and runs `git lfs pull` when the repo's `.gitattributes` uses LFS. Objects already in the store are skipped on upload.

## Auth on a PC

`grotto auth setup` seals the rclone config (Drive token and crypt secrets) to the PC's TPM with `systemd-creds --user --with-key=tpm2+host`, so the sealed file only opens for this user on this machine. It installs a systemd user service, `grotto-unlock.service`, that runs `grotto auth unlock` at login and writes the config to `$XDG_RUNTIME_DIR/grotto/rclone.conf`, which is RAM and is cleared at logout. `~/.bashrc` points `RCLONE_CONFIG` there, so rclone, grotto and git-remote-gcrypt all use it with no prompt.

On a PC with no rclone config yet, `grotto auth setup` runs the Drive sign-in in a browser and asks once for the two crypt secrets kept in Bitwarden. `grotto auth status` shows where things stand. `grotto auth lock` drops the opened copy until the next login, and `grotto auth logout` also deletes the sealed file and disables the login service, so the next `grotto auth setup` needs the Drive sign-in and the Bitwarden secrets again.

## Encrypted files

```
grotto put <file or folder> [name]   # encrypt and upload to <GROTTO_LFS_REMOTE>:Files/<name>, then verify byte for byte
grotto put <file> --rename|--overwrite|--skip # answer the clash question up front when the name is already in Files
grotto ls [folder]                   # your files with their real names
grotto ls --google                   # the same storage as Google sees it
grotto get <name> [dir]              # download and decrypt into dir (default: here)
grotto status                        # files in ~/Grotto that are new or changed since the last commit
grotto commit                        # encrypt and upload those changes to Files/, then verify
```

`~/Grotto` is an ordinary folder: drag files in, then `grotto commit`. The plaintext stays there as a working copy, and nothing is ever deleted on either side. Every upload command refuses a remote that is not `type = crypt`.

These wrap rclone on the crypt remote. Files sit under `Files/`, apart from LFS objects. The phone app cannot browse this storage; files for the phone belong in the vault.

## Moving Drive files into the vault

Unlock the vault in desktop Cryptomator, then pass its mount point. `grotto migrate` copies My Drive (skipping `Grotto/` and Google Docs) into `<mount>/From Drive`, compares every copy byte for byte with `rclone check --download`, asks once, and moves only the verified originals to Drive trash, which keeps them for 30 days. Paths that Drive holds twice in one folder are left on Drive and listed.

## Storage format

Each PR is a ref `refs/grotto/prs/<id>` pointing to a chain of commits on the empty tree (no files). Each commit is one event, and its message is a single-line JSON object:

```json
{"type":"create","author":"Name <email>","time":"2026-12-05T20:00:00Z","title":"Add feat","body":"why","base":"main","head":"feat"}
{"type":"comment","author":"...","time":"...","body":"looks good"}
{"type":"merge","author":"...","time":"...","commit":"<merge commit sha>"}
{"type":"close","author":"...","time":"..."}
```

PR state is a fold over the events, oldest first: open after `create`, then `merged` or `closed`. A new PR gets the next integer after the highest existing id.

Inspect it with plain git: `git log --format=%B refs/grotto/prs/1`.

## Sync rules

- PR logs are append-only. If both clones added events to the same PR, `grotto sync` replays the local-only events on top of the remote chain, so nothing is lost.
- If two clones created the same PR id offline (the chains share no root), the local one is renamed to the next free id and `grotto sync` says so.
- Local branches that are behind origin are fast-forwarded. Diverged branches are reported and not pushed; merge or rebase them yourself.

## Limits

- Merges are local only. A merge conflict leaves you on the base branch to resolve it, and no merge event is recorded.
- No reviews, labels, reopen or edit events yet.

## Test

```bash
go test ./...
```

`TestLFSRoundTrip` pushes an LFS file through the agent with a fake rclone and clones it back (skipped without git-lfs). The other test drives two clones of a local bare repo through create, comment, concurrent comments, merge, close, an id clash and `grotto log`.

## License

GPL-3.0-or-later. See `LICENSE`.
