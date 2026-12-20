# Omagihu

> **oma·gi·hu** *(n.)*: Omarchy, git, hub. Three syllables borrowed from the
> three things it stands between.
>
> A repository widget answers "what is dirty on this disk". Useful, and not the
> question a developer actually wakes up with. That one is: **is anything
> waiting on me?**
>
> So the account is the spine here, not the filesystem. A repository you have
> never cloned still matters, because somebody can open an issue on it this
> morning. Your local checkouts are annotations on that, not the point of it.

A GitHub mark for the [Omarchy](https://omarchy.org/) bar. Click it and the
first thing you see is what is blocked on you: reviews somebody is waiting for,
then your own pull requests that failed their checks or came back with changes
requested, then the inbox. Under that, what is in flight, and what only exists
on this machine.

The mark lights up when somebody needs you, and stays dark when they do not.
Exactly one tier is ever shown, the most severe one that is actually active. A
badge that is permanently lit is a badge nobody reads.

![preview](preview.png)

Everything comes from your own GitHub account over its own API, with a token
that only reads, and from git itself.

## Install

```bash
omarchy plugin add https://github.com/karamble/omarchy-omagihu.git --enable
cd ~/.config/omarchy/plugins/karamble.omagihu && make
bin/omagihu-setup install
```

**The last two lines matter.** No binaries are shipped here, so the three small
Go helpers are compiled on your own machine. It needs Go 1.26 or newer and
builds nothing else. `install` then seeds your first account from the `gh` CLI
and asks which folders hold your checkouts. The panel tells you plainly if you
skip either step, rather than sitting on "connecting" for ever.

### What the build guarantees

`make` runs in your shell, with your PATH, because that is what building from
source means. Within that, the build is pinned rather than open-ended:

- `GOTOOLCHAIN=local` means the go command uses the toolchain you installed. It
  will not silently fetch a different one over the network.
- `-mod=readonly` refuses to edit `go.mod` or `go.sum` mid-build, and
  `make verify` runs `go mod verify` before anything compiles, so every module
  matches the checksum committed here and cross-checked against the public
  checksum database.
- `-trimpath` keeps local paths out of the binaries, so the same inputs produce
  the same bytes. Two builds of the same commit are byte-identical.

Dependencies are not vendored. The bytes would be the same either way, and
`go.sum` is what verifies them.

There is no service to install. Omarchy runs the daemon for as long as the
plugin is enabled and stops it when it is not, so omagihu writes nothing outside
this folder and `~/.config/omagihu`.

Then open the panel. That is the whole setup.

`omarchy plugin add` clones the folder and nothing else: it runs no build step,
because Omarchy's plugin commands deliberately execute nothing from a plugin.
That is why the last two lines exist. If you skip them the panel says so and
offers to run them for you.

## Updating

```bash
omarchy plugin update karamble.omagihu
cd ~/.config/omarchy/plugins/karamble.omagihu && make && ./bin/omagihu-setup install
```

The update is a git pull inside the plugin folder. The binaries are built
locally, so the second line is needed every time: it rebuilds them and restarts
the service onto what it just built.

## Accounts

Got more than one GitHub identity? A personal one and a work one, say. Omagihu
holds as many as you like and merges them, so a repository visible to both
appears once, with every row knowing which account it came from.

```bash
bin/omagihu-setup add --host github.com   # token is read from stdin, never argv
bin/omagihu-setup list                    # what is stored, secrets redacted
bin/omagihu-setup status                  # is the service up?
```

GitHub Enterprise works too: pass its host and the API roots follow.

### Token scopes

A classic personal access token wants three:

| scope | what it buys |
| --- | --- |
| `repo` | private repositories, and their pull requests and issues |
| `read:org` | which organisations you belong to |
| `notifications` | the inbox, though `repo` also covers it |

`read:org` is the one worth knowing about, because without it nothing breaks
loudly. GitHub returns **only your public organisation memberships**, with no
error, so an organisation whose membership you have set to private looks like
one you do not belong to. Ownership is built from that list, so its
repositories are marked followed and sorted below your own work. Settings says
so on the account's line when it can tell.

It can only tell for a classic token, which announces its scopes on every
response. An answer carrying no scopes is taken at its word, which covers a
fine-grained token and a GitHub App, and equally anything that strips the
header in between. Give a fine-grained token read access to **Members** at the
organisation level if you want its repositories counted as yours.

## The daemon and its token

The panel and the `omagihu` commands reach the daemon over plain http on
loopback, with the token from `accounts.json`. Before the token is sent, the
helper looks up the listening end of that very connection in the kernel's
socket table (`/proc/net/tcp`) and sends nothing unless it belongs to you. A
program holding the port while the daemon is down or restarting gets a closed
connection, not the token. The daemon refuses to listen anywhere but loopback,
and the helper refuses to connect anywhere else.

## The off switch

Settings carries the polling rhythm as chips: **1m, 5m, 15m, 60m and Off**.
One rhythm paces both planes: GitHub is polled at it, and one local sweep over
your trusted checkouts is spread across it.

Off is a real kill switch, enforced in the daemon rather than the panel. While
it is off no request leaves the machine, no repository is inspected, no git
process is spawned and nothing is announced. The bar mark goes grey, the panel
keeps the last snapshot and says plainly that it is asleep. The choice is
remembered, so a daemon restarted while asleep comes back asleep.

```bash
bin/omagihu sleep       # stop everything
bin/omagihu every 15    # poll every 15 minutes, waking if asleep
```

## Notifications

Four domains, each switched on its own, because a notifier that fires at
everything gets muted and then the useful ones are lost with it.

| Domain | Default | Speaks when |
|--------|---------|-------------|
| Reviews | on | Somebody requests your review |
| Broken | on | Your pull request fails its checks or is sent back |
| Inbox | off | Anything at all lands in your GitHub inbox |
| Local | off | A rebase or merge is left half finished here |

Only transitions are announced. A standing failure is reported once, not every
twenty seconds, and a restart never replays what you already knew.

## Rate discipline

The polling plane costs about five account-scoped requests per cycle,
**regardless of how many repositories you have**. The one repository-scoped
request is the statistics card in a row's disclosure: fetched when you open
the row, one small query for one repository, and kept for an hour so opening
it again costs nothing. Notifications use conditional
requests: when nothing changed GitHub answers 304, which costs nothing at all
against the rate limit, and its `X-Poll-Interval` is honoured whenever it asks
for a slower cadence. Pull requests, reviews and assignments arrive together in
one batched GraphQL query.

Watching 73 repositories and two accounts for an hour barely moves the meter.

## Ask your agent instead

Omagihu speaks [MCP](https://modelcontextprotocol.io), served by the same daemon
on the same loopback listener, behind the same bearer token. The endpoint is off
until you switch it on in Settings, or with `bin/omagihu mcp on`; until then it
answers 404. Before 0.4.0 it was on unless switched off, so an install that
never touched the setting finds it off after updating, and an agent configured
against it stops getting answers until it is switched on again. Then print the
entry:

```bash
bin/omagihu-setup mcp
```

Paste that into `~/.claude.json` and your coding agent can answer "what is
uncommitted across all my repos", "is anything waiting on me", or "did demarchy's
CI pass" without shelling out and guessing. Six tools read:
`omagihu_attention`, `omagihu_inbox`, `omagihu_work`, `omagihu_repos`,
`omagihu_risk` and `omagihu_facts`. Every answer says whether the daemon was
awake, so an agent never passes stale data off as current.

Three more let an agent wait for something rather than keep looking:
`omagihu_catalogue` says what can be watched, `omagihu_alerts` says what already
is, and `omagihu_agents` says who can be woken. `omagihu_arm`, `omagihu_edit`
and `omagihu_disarm` change those watches. They write to omagihu's own trigger
store and to nothing else: no agent instructions are installed anywhere, and
arming a watch never touches GitHub or a repository.

The bearer token can be recycled from Settings at any time, with a button to
copy it or the whole config entry straight to the clipboard.

## Wake me when

Everything above is a thing you notice when you look. An alert is the other
half: a standing question put to the daemon, which rings when the answer
changes and then stops bothering you.

Arm one from the bell in the panel, or from the command line:

```bash
bin/omagihu-setup catalogue
bin/omagihu-setup arm work.reviewRequests appears --expires 7d --standing \
  --reason "a review landing blocks the release branch"
bin/omagihu-setup arm facts appears --where kind=ci-red-on-head \
  --deliver repo --expires 4d --reason "read the failing job before pushing"
```

Nineteen watchable paths, six operators. `appears` and `disappears` on any
list, `count` and `crosses` on any number, `becomes` on any status, and `ages`
for the one thing a count cannot say: that a single pull request has gone quiet.

An alarm goes to a herdr agent, to whichever agent is working inside the
checkout it concerns, or to your desktop. It carries the condition, the time and
the reason you wrote, and **no values**: whoever is woken reads omagihu itself
through the MCP tools. Alerts observe and ring; nothing is pushed, merged,
closed or marked read because one fired.

Four rules keep it from becoming noise: the first sample never fires, a missing
sample is not a transition, nothing fires while monitoring is off, and every
watch must carry an expiry, because nothing stays armed for ever.

## What it watches locally

Configurable roots, `~/go/src` and `~/Projects` among the defaults. fsnotify
reacts to git operations the instant they happen, so there is no scan budget and
no repository cap. A sweep catches working tree edits, which never touch
`.git`. It reads one trusted checkout at a time, spaced so a whole pass takes
the polling rhythm, and runs only `git status` unless something under `.git`
moved, with a full read at least every ten minutes as a backstop. Git runs at
a lowered priority (nice 10), so a game or a build in the foreground comes
first.

### Trusted checkouts

Every checkout under the roots is listed, but git runs only in the ones you have
trusted. Git reads a repository's own `.git/config`, and some of its settings
name a program for git to run: `core.fsmonitor` on every status,
`core.sshCommand` and credential helpers on every fetch, filter drivers, hooks.
A clone never carries those over from the remote, but a checkout copied or
unpacked with its `.git` directory does, and a watcher that inspected it on
sight would run that program as you. So a checkout nobody has trusted shows its
name, path and lock, and nothing else: no status, no worktree listing, no fetch.

Trust a checkout from its row in the Repos view, or every untrusted one at once
from the row above the list, which first shows the untrusted list and only then
offers to trust all of it. From a terminal:

```bash
bin/omagihu trust ~/go/src/github.com/you/project   # one or more paths
bin/omagihu trust-all       # every checkout the daemon lists as untrusted
bin/omagihu untrust <path>  # git stops running there
bin/omagihu trusted         # what is trusted
```

The list is `~/.config/omagihu/trusted.json`, mode 0600, beside the account
store. Only the helper writes it. The daemon reads it, notices a change within a
second, and has no route that writes it; no MCP tool touches it either, so
holding the bearer token does not decide where git runs. A list that is a link,
or readable by others, is refused, and then nothing is trusted and the panel
says why. Git itself is run as `/usr/bin/git`, never whatever comes first on
`PATH`.

Updating from a version without trust lists every checkout as untrusted once,
on purpose: carrying an old install over as trusted would trust whatever was
already sitting in the roots. One press of the trust row puts you back where you
were.

Three signals the usual repo widget does not have:

- **Unpushed commits.** Not "ahead of upstream", but commits reachable from HEAD
  and from no remote at all: work that exists only on this machine. A repository
  with no remote is never flagged, because there is nowhere to push it.
- **Interrupted operations.** A half finished rebase, an unresolved merge, a
  bisect still running. The states you find weeks later by accident.
- **Base divergence.** How far the branch you are on has fallen behind the one
  it will merge into, without going to look: upstream's default branch for a
  fork, origin's for a repository you push to directly. Both are read from
  `<remote>/HEAD`, so a checkout made by `git init` rather than `git clone` has
  nothing on disk naming its default branch until `git remote set-head origin
  -a` fills it in.

## Removal

Removing or disabling the plugin stops the daemon by itself, so the only thing
left to decide is whether to keep your tokens:

```bash
cd ~/.config/omarchy/plugins/karamble.omagihu
bin/omagihu-setup uninstall --purge    # delete the stored tokens and watches
omarchy plugin remove karamble.omagihu --yes
```

Purge first, because it lives in the folder that is about to go. Skip it and the
plugin still leaves cleanly; what stays is `~/.config/omagihu`, which is your
account store, and deleting that without being asked would be the wrong default.

Omarchy runs no script of ours on removal, but it does unload the plugin before
it deletes anything, and the daemon is the plugin's own child: no widget, no
daemon, and nothing polling GitHub. That is the same promise the off switch
makes, and it holds whether you disable the widget or remove it outright.

Updating is gentler: `omarchy plugin update` fetches and resets, so `bin/` is
left where it is. The binaries are then older than the source beside them, which
is what the second line of **Updating** is for. Running `omarchy plugin add`
again over an existing install is the harsh one: it clones afresh and the
helpers go with the old folder, so rebuild after that too.

## Read only, on purpose

Omagihu opens things. It never changes them. No pushing, no branch deletion, no
marking notifications read, nothing written to a remote or to your history, and
nothing written outside its own directory: it installs no instructions for your
coding agents and touches no configuration but its own.

The only things it writes are its own: the account store, the settings, the
trust list you edit, and the watches you or an agent arm. An alert observes and rings. Acting on the reason
stays your job, which is also what keeps the wake-up free of values.

## Licence

ISC. See [LICENSE](LICENSE).
