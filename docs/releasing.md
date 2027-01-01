# Releasing the driver

A tag makes a release of `warden-driver-hyperv.exe`, with no other approval.
Push one tag at a time:

| Tag | On | Published as | Who can push it |
|---|---|---|---|
| `vX.Y.Z-dev.N`, `vX.Y.Z-rc.N`, N from 1 | `program/componentization` | a GitHub pre-release, never marked latest | anyone with write access to this repository |
| `vX.Y.Z` | `main` | a release | only an admin of the organization, by the repository's rule `release tags reserved` |

A second rule, `tags immutable`, lets nobody move or delete a tag.

Versions start at 1.0.0: the first pre-release is `v1.0.0-dev.1`.
[`release.yml`](../.github/workflows/release.yml) refuses any other tag `v*`,
and a tag on another branch, before it builds anything. The version is the
tag's without its `v`: `make driver VERSION=<version>` puts it in the driver,
whose `describe` gives it, and with it the [service's page](service.md) at that
tag.

The network service is released apart, by its own tags `service/vX.Y.Z` and
[`release-service.yml`](../.github/workflows/release-service.yml), as an
archive. A tag of one releases nothing of the other.

Tag a commit of `program/componentization` whose `ci` passed, and push the tag
alone. Look first: the workflow checks the tag's form, and neither its branch nor
that `ci` passed. It publishes `service/vX.Y.Z` and nothing else, so a service's
`-dev` or `-rc` tag makes no release. Only an admin of the organization can push
`service/vX.Y.Z`, and nobody can move it, by the two rules above. Its steps but
the publishing run on every pull request, as the job `release-build` of `ci`.

When a driver's release sends its reader to a new version of the service
([Get it](service.md#get-it), and the notes in `release.yml`), tag the service
first, and the driver once that release is published.

## What a release holds

| File | What |
|---|---|
| `warden-driver-hyperv-windows-amd64.exe` | The driver itself, with the guest executor inside |
| `registry-entry-hyperv-windows-amd64.json` | Its entry for a driver registry: what its `describe` states, its address in the release and its SHA-256 digest |
| `third-party-licenses.txt` | The licence texts of everything in the driver |

The file is built on a Windows machine, which runs the driver contract's static
checks on it and makes its entry by running its `describe`. That exact file is
published. No build is run with it there: GitHub's machines have no Hyper-V.

The driver holds Go code alone, under the Apache, MIT and BSD licences, whose
texts are enough. It embeds no program under the GPL, so a release offers no
source: the relay, whose image has a Linux kernel, is
[a release of its own](https://github.com/buildwarden/buildwarden-relay),
which the driver downloads and which states its own terms.

A tag is never moved and a published release never replaced: a fault is fixed
by a new version.

## Tagging

Tag a commit of the branch whose `ci` passed, and push the tag, alone:

```sh
git tag v1.0.0-dev.2 <commit>
git push origin v1.0.0-dev.2
```

## A dry run

Label a pull request `release`: the workflow runs everything but the tag's
check and the publishing, on the pull request's own head, and again at each
push, which cancels the run of the older head. Its version is `0.0.0-dryrun`,
and its entry names an address that does not exist. The files are kept for 14
days, as the run's artifact `release`:

```sh
run=$(gh run list -w release.yml -c "$(git rev-parse HEAD)" -L 1 --json databaseId -q '.[0].databaseId')
gh run download "$run" -n release -D dist/release
```

## A failed run

Run it again from the Actions page with **Re-run failed jobs**. The publish job
takes the files the build left, and replaces a draft that a failed run left. A
fault in the code needs a new version: the one that failed stays unused.
