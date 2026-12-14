pragma ComponentBehavior: Bound

import QtQuick
import QtQuick.Layouts
import Quickshell
import Quickshell.Io
import qs.Commons
import qs.Commons as Commons
import qs.Ui

// Omagihu is developer and account centric: the bar answers "does anything want
// me right now", and the panel opens on the dashboard, which is the mission
// critical view. All the work happens in bin/omagihud; this reads one JSON
// document from bin/omagihu and renders it.
Panel {
  id: root
  moduleName: "karamble.omagihu"
  ipcTarget: "karamble.omagihu"

  // Panel, unlike BarWidget, does not lift the bar's geometry off the host, so
  // it is read here. On a left or right bar the widget spans the bar's
  // thickness and one icon slot along it. BarIconButton sizes itself the same
  // way and the popup places itself from bar.position, so this states the
  // contract rather than adding a second layout.
  readonly property bool vertical: bar ? bar.vertical === true : false
  readonly property int barSize: bar && bar.barSize > 0 ? bar.barSize : Style.bar.sizeHorizontal

  implicitWidth: vertical ? barSize : button.implicitWidth
  implicitHeight: button.implicitHeight

  // ---- settings, every fallback mirrors a manifest default
  readonly property string addr: setting("addr", "127.0.0.1:8099")
  readonly property int refreshSec: Math.max(5, Number(setting("refreshSec", 60)))
  readonly property bool countLocalRisk: setting("countLocalRisk", true) === true

  // ---- state fed by the helper
  property var snap: null
  // Which tab the card is showing. A string because there are four of them.
  property string view: "dashboard"

  // The keyboard cursor into the active view's rows; -1 means nothing is under
  // it and the panel is being driven by shortcuts or the mouse. It is a plain
  // property rather than focus, because a row is a drawing, not a control: the
  // row that holds it is found by asking who has hasCursor.
  property int cursor: -1
  // Which of the current row's actions is under the cursor. h and l walk these.
  property int actionIndex: 0
  onCursorChanged: {
    root.actionIndex = 0
    Qt.callLater(root.revealCursor)
  }
  // Every view answers the same small contract: rowCount, actionCount(row),
  // activateRow(row, action) and formFocused. The panel never learns what a
  // row is.
  readonly property var activeView: viewLoader.item

  function clampCursor() {
    if (!root.activeView) { root.cursor = -1; return }
    if (root.cursor >= root.activeView.rowCount)
      root.cursor = root.activeView.rowCount - 1
  }
  onSnapChanged: root.clampCursor()

  // cursorItem walks down for whoever is painting the cursor, so it can be
  // scrolled into view. The first hit wins, and a row is checked before the
  // buttons inside it.
  function cursorItem(item) {
    if (!item || !item.visible) return null
    if (item.hasCursor === true) return item
    var kids = item.children || []
    for (var i = 0; i < kids.length; i++) {
      var hit = root.cursorItem(kids[i])
      if (hit) return hit
    }
    return null
  }

  function revealCursor() {
    if (root.cursor < 0) return
    flick.revealItem(root.cursorItem(contentCol))
  }

  // moveCursor is the whole of the navigation: up and down walk rows, left and
  // right walk whatever that row carries.
  function moveCursor(dx, dy) {
    if (!root.activeView) return
    if (dy !== 0) {
      var n = root.activeView.rowCount
      if (n <= 0) return
      root.cursor = root.cursor < 0 ? (dy > 0 ? 0 : n - 1)
                                    : (root.cursor + dy + n) % n
      return
    }
    if (dx !== 0) {
      var actions = root.activeView.actionCount(root.cursor)
      if (actions <= 1) return
      root.actionIndex = (root.actionIndex + dx + actions) % actions
    }
  }

  function activateCursor() {
    if (!root.activeView || root.cursor < 0) return
    root.activeView.activateRow(root.cursor, root.actionIndex)
  }

  // Focus comes back to the key catcher whenever a form lets go of it, so the
  // letters start working again the moment the form is gone.
  function reclaimKeys() {
    if (keyCatcher) keyCatcher.forceActiveFocus()
  }
  // Set when the helper cannot be started at all. bin/ is deliberately not
  // committed, so a fresh clone lands here and has to say so rather than sit
  // on "connecting" for ever.
  property bool helperMissing: false
  // Set when the helpers exist but were built before the source they came
  // from. omarchy plugin update fast-forwards the checkout and never compiles,
  // so the panel would otherwise keep running last month's binary against this
  // month's code with nothing on screen to say so. Distinct from
  // helperMissing: a stale binary still answers, it is just behind.
  property bool helperStale: false
  property string lastError: ""

  readonly property color foreground: bar ? bar.foreground : Commons.Color.foreground
  readonly property string fontFamily: bar ? bar.fontFamily : Style.font.family

  readonly property var alerts: snap && snap.alerts ? snap.alerts : []
  // The catalogue and the herdr roster only matter on the alerts board, so they
  // are read when it opens rather than on every refresh.
  property var catalogue: []
  property var agents: []
  property string agentNote: ""
  property string armError: ""
  // What the bell has to answer for: watches that are still waiting.
  readonly property int armedCount: {
    var n = 0
    for (var i = 0; i < root.alerts.length; i++) {
      var st = String(root.alerts[i].status || "")
      if (st === "armed" || st === "rearming" || st === "no-sample") n++
    }
    return n
  }

  readonly property var attention: snap && snap.attention ? snap.attention : null
  readonly property var health: snap && snap.health ? snap.health : null
  // The daemon owns these; the panel only reflects and requests changes.
  readonly property bool monitoring: root.health ? root.health.monitoring === true : true
  readonly property int intervalMin: root.health && root.health.intervalMin > 0 ? root.health.intervalMin : 5
  readonly property bool mcpEnabled: root.health ? root.health.mcpEnabled === true : false
  readonly property bool fetchEnabled: root.health ? root.health.fetchEnabled === true : true
  readonly property int fetchMin: root.health && root.health.fetchMin > 0 ? root.health.fetchMin : 30
  readonly property var notifyPrefs: root.health && root.health.notify ? root.health.notify : null

  function notifyEnabled(domain) {
    if (!root.notifyPrefs) return false
    return root.notifyPrefs[domain] === true
  }

  // The freshly minted bearer token, held only until the panel closes. It is
  // shown once, at the moment it is created, because that is when it has to be
  // copied into ~/.claude.json.
  property string newToken: ""
  property string newEntry: "" 
  readonly property string level: {
    // Asleep is its own state: nothing is being watched, so nothing may shout.
    if (!root.monitoring) return "asleep"
    if (!root.attention) return "clear"
    // Local risk is a notice, and the user can silence it entirely.
    if (root.attention.level === "notice" && !root.countLocalRisk) return "clear"
    return root.attention.level
  }
  readonly property int barCount: root.level === "clear" ? 0 : (root.attention ? root.attention.count : 0)

  // Nerd Font glyphs, written as real characters because an escape sequence is
  // not decoded here. F126 is the branch mark, F021 the refresh arrow.
  readonly property string iconBranch: ""
  readonly property string iconRefresh: ""
  readonly property string iconCheck: ""
  readonly property string iconCross: ""
  readonly property string iconClock: ""
  // Font Awesome's lock, for a checkout git is not run in.
  readonly property string iconLock: "\uf023"
  readonly property string iconWarn: ""
  readonly property string iconDot: ""
  readonly property string iconBell: ""
  readonly property string iconCog: ""
  readonly property string iconPlus: ""
  readonly property string iconTrash: ""
  readonly property string iconChevronRight: ""
  readonly property string iconChevronDown: ""
  readonly property string iconCaretRight: ""
  readonly property string iconCaretDown: ""
  readonly property string iconOpen: ""
  // What a thing is, for the figures and the section titles: a star, an eye,
  // a pull request and an issue in the octicon shapes GitHub itself draws,
  // the GitHub mark, the git mark, a task list for the working tree, the
  // exchange arrows for reconciling, an inbox, a review's speech bubbles.
  readonly property string iconStar: ""
  readonly property string iconEye: ""
  readonly property string iconPr: ""
  readonly property string iconIssue: ""
  readonly property string iconGithub: ""
  readonly property string iconGit: ""
  readonly property string iconTree: ""
  readonly property string iconExchange: ""
  readonly property string iconInbox: ""
  readonly property string iconReview: ""

  // The theme has no green, and a colour that ignores the theme sits wrong the
  // moment it changes. A passing check, a clean tree and a fired watch are
  // the plain state, so they wear the plain foreground; what is wrong wears
  // urgent, what wants a hand wears accent, and that is the whole scale.
  readonly property color toneOk: root.foreground

  // One label per fact kind, read by every view, so the same drift never
  // wears two names. "FORK BEHIND" rather than "BEHIND": the repositories
  // view already says "N BEHIND" for a branch trailing its tracking ref.
  function factLabel(kind) {
    return ({
      "missing-work": "MISSING WORK",
      "ci-red-on-head": "CI RED HERE",
      "changes-requested": "SENT BACK",
      "stale-branch": "MERGED",
      "fork-behind": "FORK BEHIND",
      "detached-work": "DETACHED WORK",
      "no-remote": "NO REMOTE",
      "pr-base-moved": "BASE MOVED"
    })[kind] || String(kind).toUpperCase()
  }

  readonly property string pluginDir: Qt.resolvedUrl(".").toString().replace(/^file:\/\//, "").replace(/\/$/, "")
  // A closed environment for every child of the panel.
  readonly property var childEnv: ({
    "PATH": "/usr/bin:/bin",
    "HOME": Quickshell.env("HOME") || ""
  })

  readonly property string helperPath: pluginDir + "/bin/omagihu"
  readonly property string setupPath: pluginDir + "/bin/omagihu-setup"

  // Re-read the daemon's current view, checking first that there is still a
  // helper to read it with.
  function refresh() {
    if (!helperProbe.running) helperProbe.running = true
    if (!setupProbe.running) setupProbe.running = true
    if (!stalenessProbe.running) stalenessProbe.running = true
    if (!fetchProc.running) fetchProc.running = true
  }

  // Ask the daemon to go and look now, then re-read. The button says Refresh,
  // so it has to mean the data and not just the view.
  function refreshNow() {
    if (controlProc.running) {
      root.refresh()
      return
    }
    controlProc.args = ["refresh", "--addr", root.addr]
    controlProc.running = true
  }

  function setView(name) {
    root.view = name
    root.cursor = -1
    flick.contentY = 0
    if (name === "alerts") root.loadAlertsData()
  }

  // The catalogue is fixed for the life of the daemon; the herdr roster is not,
  // so both are re-read whenever the board is opened.
  function loadAlertsData() {
    root.armError = ""
    if (!catalogueProc.running) catalogueProc.running = true
    if (!agentsProc.running) agentsProc.running = true
  }

  // Arming takes the whole trigger as one JSON document, so the panel and the
  // command line put the same thing on the wire.
  function armTrigger(doc) {
    if (alertProc.running) return
    root.armError = ""
    alertProc.args = ["arm", JSON.stringify(doc), "--addr", root.addr]
    alertProc.running = true
  }

  // Editing keeps the watch's id and its owner: it is the same question, asked
  // differently, so the daemon merges rather than replacing.
  function editTrigger(id, doc) {
    if (alertProc.running) return
    root.armError = ""
    alertProc.args = ["edit", id, JSON.stringify(doc), "--addr", root.addr]
    alertProc.running = true
  }

  function disarmTrigger(id) {
    if (alertProc.running) return
    root.armError = ""
    alertProc.args = ["disarm", id, "--addr", root.addr]
    alertProc.running = true
  }

  // The kill switch, as one key. Waking restores the rhythm the daemon already
  // holds rather than inventing a new one.
  function toggleMonitoring() {
    root.setRhythm(root.monitoring ? 0 : root.intervalMin)
  }

  // Rhythm changes go to the daemon, which owns the schedule and persists it.
  // A minutes value of zero means stop polling entirely.
  function setRhythm(minutes) {
    if (controlProc.running) return
    controlProc.args = minutes > 0
      ? ["every", String(minutes), "--addr", root.addr]
      : ["sleep", "--addr", root.addr]
    controlProc.running = true
  }

  // The MCP endpoint is served by the daemon on the same listener and behind
  // the same bearer token, so this only decides whether it answers at all.
  // One domain of desktop notification at a time, so a noisy one can be muted
  // without silencing the ones that mean somebody is waiting.
  // Copying goes through the helper, which reads the value from the 0600 store
  // and pipes it to wl-copy on stdin. Passing a token through argv would put it
  // where any process could read it.
  property string copied: ""
  function copyToClipboard(what) {
    if (copyProc.running) return
    copyProc.what = what
    copyProc.running = true
  }

  function setNotify(domain, on) {
    if (controlProc.running) return
    controlProc.args = ["notify", domain, on ? "on" : "off", "--addr", root.addr]
    controlProc.running = true
  }

  // Background fetch keeps "unpushed" and "behind" honest. Without it those
  // counts drift, because a commit looks unpushed until the local copy of the
  // remote refs catches up.
  function setFetch(on, everyMin) {
    if (controlProc.running) return
    controlProc.args = everyMin > 0
      ? ["fetch", on ? "on" : "off", String(everyMin), "--addr", root.addr]
      : ["fetch", on ? "on" : "off", "--addr", root.addr]
    controlProc.running = true
  }

  // A checkout that is meant to have no remote is marked from its own row,
  // and unmarked from the same place.
  function setLocalOnly(path, on) {
    if (controlProc.running) return
    controlProc.args = ["local-only", String(path), on ? "on" : "off", "--addr", root.addr]
    controlProc.running = true
  }

  // Dashboard sections fold away and come back from their own chips; "all"
  // shown brings every section back. A view filter that the daemon keeps.
  function setSectionHidden(key, hidden) {
    if (controlProc.running) return
    controlProc.args = ["section", String(key), hidden ? "hide" : "show", "--addr", root.addr]
    controlProc.running = true
  }

  function setMCP(on) {
    if (controlProc.running) return
    controlProc.args = ["mcp", on ? "on" : "off", "--addr", root.addr]
    controlProc.running = true
  }

  // Trusting a checkout lets git run in it. The helper writes the trust list
  // itself: the daemon has no route for it, so nothing that holds the bearer
  // token can trust a checkout. The daemon notices the write and inspects
  // within a moment, which the second read below picks up.
  property string trustError: ""
  function trustCheckouts(paths) {
    if (trustProc.running || !paths || paths.length === 0) return
    trustProc.args = ["trust"].concat(paths)
    trustProc.running = true
  }

  // Recycling mints a new bearer token, which locks out every client holding
  // the old one. That is the point of it.
  function recycleToken() {
    if (controlProc.running) return
    root.newToken = ""
    root.newEntry = ""
    controlProc.args = ["recycle", "--addr", root.addr]
    controlProc.running = true
  }

  function forgetToken() {
    root.newToken = ""
    root.newEntry = ""
  }

  // Anything needing a prompt or a build runs in a floating terminal, the way
  // the rest of Omarchy does it. The launcher takes one shell string.
  // Detached on purpose. A Process owned by this panel dies with it, and
  // launching a terminal takes the focus that closes the card, so the terminal
  // was being reaped a moment into make: it flashed up, never reached "press
  // any key to close", and each press only got as far as Go's cache allowed,
  // which is why it looked like it needed three. execDetached is what the bar
  // itself uses for exactly this, and hands the terminal to the session.
  // The launcher embeds what it is given in a bash -c string, so anything
  // interpolated into a command has to be quoted for a shell. Single quotes
  // with '\'' escaping is the only form with no exceptions.
  function shellQuote(s) {
    return "'" + String(s).replace(/'/g, "'\\''") + "'"
  }

  // Absolute, so the launcher is not resolved through whatever PATH the shell
  // inherited.
  readonly property string launcher:
    "/usr/share/omarchy/bin/omarchy-launch-floating-terminal-with-presentation"

  // The shell owns the daemon, so a fresh binary on disk changes nothing until
  // the shell starts it. Absolute for the same reason the launcher is.
  readonly property string restarter:
    "/usr/share/omarchy/bin/omarchy-restart-shell"

  function runSetup(command) {
    Quickshell.execDetached([root.launcher, command])
  }

  // First run: build the helpers, then install the service. One click instead
  // of a wall of text to retype.
  //
  // make -C rather than "cd X && make", so the only separator left is the one
  // between building and installing, and every path is quoted.
  function runBuildAndInstall() {
    root.runSetup("make -C " + root.shellQuote(root.pluginDir) +
                  " && " + root.shellQuote(root.setupPath) + " install")
  }

  // A rebuild is not a first install: omagihu-setup install seeds an account
  // and asks which directories to watch, which is the wrong thing to put in
  // front of somebody whose only problem is an out-of-date binary. Compile,
  // then restart the shell, because that is what actually replaces the running
  // daemon.
  function runRebuild() {
    root.runSetup("make -C " + root.shellQuote(root.pluginDir) +
                  " && " + root.shellQuote(root.restarter))
  }

  function runSetupCommand(sub) {
    // Without the helpers this would hand the user a bare shell error, so send
    // them to the one thing that fixes it instead.
    if (root.helperMissing) {
      root.runBuildAndInstall()
      return
    }
    root.runSetup(root.shellQuote(root.setupPath) + " " + root.shellQuote(sub))
  }

  function openUrl(url) {
    if (!url) return
    // Detached, for the same reason the terminal launcher above is. Opening a
    // link hands focus to the browser, that focus loss closes this card, and a
    // Process this panel owns is reaped as the card goes: the helper died
    // before xdg-open was away, so a click did nothing unless the browser
    // happened to already be running and win the race.
    //
    // An argv array goes straight to exec with no shell, so unlike runSetup
    // there is nothing here to quote. The helper still checks the scheme
    // before it opens anything.
    Quickshell.execDetached([root.helperPath, "open", String(url)])
  }


  // A helper that never exits would hold a StdioCollector filling without
  // bound, so every child gets a budget. Killing the leader alone is not
  // enough: the negative id reaches anything the helper spawned.
  readonly property int childBudgetMs: 20000

  Process { id: reaper; clearEnvironment: true; environment: root.childEnv }

  function reap(pid, name) {
    if (!pid || pid <= 0) return
    reaper.command = ["/usr/bin/kill", "-TERM", "--", String(pid), "-" + pid]
    reaper.running = true
  }

  Timer {
    interval: 1000
    repeat: true
    running: true
    property var budgets: ({})
    onTriggered: {
      var procs = [
        { p: helperProbe, n: "helper probe" },
        { p: setupProbe, n: "setup probe" },
        { p: fetchProc, n: "dashboard read" },
        { p: controlProc, n: "command" },
        { p: trustProc, n: "trust" },
        { p: alertProc, n: "alerts read" },
        { p: catalogueProc, n: "catalogue read" },
        { p: agentsProc, n: "agents read" },
        { p: copyProc, n: "clipboard copy" }
      ]
      for (var i = 0; i < procs.length; i++) {
        var e = procs[i]
        if (!e.p.running) { budgets[e.n] = 0; continue }
        budgets[e.n] = (budgets[e.n] || 0) + interval
        if (budgets[e.n] >= root.childBudgetMs) {
          root.reap(e.p.processId, e.n)
          e.p.running = false
          budgets[e.n] = 0
        }
      }
    }
  }

  Component.onCompleted: refresh()
  onOpenedChanged: {
    if (opened) refresh()
    // Closing the card forgets the token, so it is not sitting on screen the
    // next time the panel is opened.
    else root.forgetToken()
  }

  Timer {
    interval: root.refreshSec * 1000
    running: true
    repeat: true
    onTriggered: root.refresh()
  }

  // Whether the helper exists is asked directly, because inferring it from the
  // daemon is wrong in the case that actually bites: omarchy plugin add
  // re-clones the folder and deletes bin/ while the daemon keeps running from
  // the file it already opened. The panel then looks healthy and every button
  // that shells out fails with a bare "No such file or directory".
  // Both helpers, because an interrupted build leaves one without the other and
  // the panel would otherwise call itself ready while the setup buttons were
  // still broken. Two probes rather than one shell: no PATH lookup, no string.
  property bool helperOk: false
  property bool setupOk: false

  function settleProbes() {
    root.helperMissing = !(root.helperOk && root.setupOk)
    if (root.helperMissing) root.snap = null
  }

  Process {
    id: helperProbe
    clearEnvironment: true
    environment: root.childEnv
    command: ["/usr/bin/test", "-x", root.helperPath]
    onExited: function(code, status) {
      root.helperOk = code === 0
      root.settleProbes()
    }
  }

  Process {
    id: setupProbe
    clearEnvironment: true
    environment: root.childEnv
    command: ["/usr/bin/test", "-x", root.setupPath]
    onExited: function(code, status) {
      root.setupOk = code === 0
      root.settleProbes()
    }
  }

  // Whether the helpers are older than what they were built from. find exits
  // zero whether or not it matches, so unlike the two probes above this one is
  // read from stdout: any path at all means something changed after the build.
  // -quit stops at the first, so the cost does not grow with the checkout.
  //
  // Only Go that reaches the binary counts. QML is read at load, so a QML
  // change needs the shell restarted rather than anything compiled. Tests are
  // left out for the same reason and it matters more than it sounds: most
  // commits touch a test, so counting them would light the badge after almost
  // every update for a rebuild that changes nothing, and a badge that is
  // usually wrong stops being read.
  Process {
    id: stalenessProbe
    clearEnvironment: true
    environment: root.childEnv
    command: ["/usr/bin/find", root.pluginDir,
              "(", "-name", "*.go", "-not", "-name", "*_test.go",
              "-o", "-name", "go.mod", "-o", "-name", "go.sum", ")",
              "-newer", root.helperPath, "-print", "-quit"]

    stdout: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        // A missing helper makes find fail with nothing on stdout, which reads
        // as current. That is right: helperMissing already covers it and is
        // the more useful thing to say.
        root.helperStale = String(text || "").trim() !== ""
      }
    }
  }

  Process {
    id: fetchProc
    clearEnvironment: true
    environment: root.childEnv
    command: [root.helperPath, "dashboard", "--addr", root.addr]

    onExited: function(code, status) {
      // Quickshell reports a binary that will not start as a non-zero exit with
      // no output, which is exactly the unbuilt case.
      if (code !== 0 && !root.snap) root.helperMissing = true
    }

    stdout: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        var raw = String(text || "")
        if (raw.trim() === "") return
        try {
          root.snap = JSON.parse(raw)
          root.helperMissing = false
          root.lastError = ""
        } catch (e) {
          root.lastError = "unreadable helper output"
        }
      }
    }

    stderr: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        var msg = String(text || "").trim()
        if (msg !== "") root.lastError = msg.split("\n")[0]
      }
    }
  }

  // ---- repository statistics, asked for when a row is disclosed
  //
  // One answer per origin, exactly as the helper printed it, so a second
  // disclosure inside the daemon's hour is instant and never shows a
  // flicker. A missing entry means nothing has been asked yet; an entry
  // with loading set means the helper is out asking.
  property var repoStats: ({})
  property var statsQueue: []

  function statsFor(origin) {
    var entry = root.repoStats[origin]
    return entry === undefined ? null : entry
  }

  function rememberStats(origin, entry) {
    var next = ({})
    for (var k in root.repoStats) next[k] = root.repoStats[k]
    next[origin] = entry
    root.repoStats = next
  }

  // requestStats asks unless an answer is still inside its window. A failed
  // answer is asked again on the next disclosure, since the daemon may have
  // recovered.
  function requestStats(origin) {
    if (!origin) return
    var have = root.statsFor(origin)
    if (have && have.loading) return
    if (have && !have.error && have.expiresAt && Date.parse(have.expiresAt) > Date.now()) return
    root.rememberStats(origin, { loading: true, stats: have && have.stats ? have.stats : null })
    if (statsProc.running) { root.statsQueue = root.statsQueue.concat([origin]); return }
    statsProc.origin = origin
    statsProc.running = true
  }

  Process {
    id: statsProc
    clearEnvironment: true
    environment: root.childEnv
    property string origin: ""
    command: [root.helperPath, "stats", statsProc.origin, "--addr", root.addr]

    onExited: function(code, status) {
      var asked = statsProc.origin
      var have = root.statsFor(asked)
      // A helper that printed nothing failed before it reached the daemon.
      if (have && have.loading) root.rememberStats(asked, { error: "could not ask the daemon", stats: have.stats })
      if (root.statsQueue.length > 0) {
        var next = root.statsQueue[0]
        root.statsQueue = root.statsQueue.slice(1)
        statsProc.origin = next
        statsProc.running = true
      }
    }

    stdout: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        var raw = String(text || "")
        if (raw.trim() === "") return
        try {
          root.rememberStats(statsProc.origin, JSON.parse(raw))
        } catch (e) {
          root.rememberStats(statsProc.origin, { error: "unreadable helper output" })
        }
      }
    }
  }

  Process {
    id: controlProc
    clearEnvironment: true
    environment: root.childEnv
    property var args: []
    command: [root.helperPath].concat(controlProc.args)
    // Re-read straight away so the chips reflect what the daemon actually did
    // rather than what was asked for.
    onExited: root.refresh()

    stdout: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        var raw = String(text || "").trim()
        if (raw === "") return
        try {
          var reply = JSON.parse(raw)
          if (reply.token) {
            root.newToken = String(reply.token)
            root.newEntry = JSON.stringify(reply.entry, null, 2)
          }
        } catch (e) {
          // Every other control command answers with something we do not need.
        }
      }
    }
  }

  Process {
    id: trustProc
    clearEnvironment: true
    environment: root.childEnv
    property var args: []
    command: [root.helperPath].concat(trustProc.args)
    onExited: function(code, status) {
      if (code === 0) root.trustError = ""
      root.refresh()
      trustSettle.restart()
    }

    stderr: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        var msg = String(text || "").trim()
        if (msg !== "") root.trustError = msg.replace(/^omagihu: /, "").split("\n")[0]
      }
    }
  }

  // The inspection the trust change starts lands after the first read.
  Timer {
    id: trustSettle
    interval: 1500
    repeat: false
    onTriggered: root.refresh()
  }

  // Arming and disarming answer with a reason when they refuse, and that reason
  // is the only useful thing on screen when a watch will not take.
  Process {
    id: alertProc
    clearEnvironment: true
    environment: root.childEnv
    property var args: []
    command: [root.helperPath].concat(alertProc.args)
    onExited: function(code, status) {
      if (code === 0) root.armError = ""
      root.refresh()
    }

    stderr: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        var msg = String(text || "").trim()
        if (msg !== "") root.armError = msg.replace(/^omagihu: /, "").split("\n")[0]
      }
    }
  }

  Process {
    id: catalogueProc
    clearEnvironment: true
    environment: root.childEnv
    command: [root.helperPath, "catalogue", "--addr", root.addr]
    stdout: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        try {
          var reply = JSON.parse(String(text || ""))
          root.catalogue = reply.paths || []
        } catch (e) { }
      }
    }
  }

  Process {
    id: agentsProc
    clearEnvironment: true
    environment: root.childEnv
    command: [root.helperPath, "agents", "--addr", root.addr]
    stdout: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        try {
          var reply = JSON.parse(String(text || ""))
          root.agents = reply.agents || []
          root.agentNote = String(reply.note || "")
        } catch (e) { }
      }
    }
  }

  Process {
    id: copyProc
    clearEnvironment: true
    environment: root.childEnv
    property string what: "entry"
    command: [root.helperPath, "clip", copyProc.what, "--addr", root.addr]
    onExited: function(code, status) {
      root.copied = code === 0 ? copyProc.what : ""
      copiedReset.restart()
    }
  }

  // The "copied" acknowledgement is transient: it confirms the action and then
  // gets out of the way.
  Timer {
    id: copiedReset
    interval: 2500
    onTriggered: root.copied = ""
  }

  BarIconButton {
    id: button
    anchors.fill: parent
    bar: root.bar
    // BarIconButton renders text through OpticalGlyph, a single glyph canvas
    // with labelVisible false, so the bar carries the mark alone. The counts
    // live in the tooltip and the panel.
    text: root.iconBranch
    active: root.level === "urgent" || root.level === "warn"
    // The bar's own foreground, not the theme's: on a transparent bar it is
    // mixed against the wallpaper, and the panel below keeps root.foreground.
    foreground: {
      if (root.helperMissing) return Util.alpha(root.barForeground, 0.5)
      if (root.level === "asleep") return Util.alpha(root.barForeground, 0.4)
      if (root.level === "urgent") return Commons.Color.urgent
      if (root.level === "warn") return Commons.Color.accent
      if (root.level === "notice") return Util.alpha(root.barForeground, 0.8)
      return root.barForeground
    }
    tooltipText: {
      if (root.helperMissing) return "Omagihu: not built yet, run make in the plugin directory"
      if (root.helperStale) return "Omagihu: the helpers are older than the source, rebuild to pick up the change"
      if (!root.snap) return "Omagihu: connecting"
      if (!root.monitoring) return "Omagihu: asleep\nNothing is being polled and no data leaves this machine."
      var a = root.attention
      if (!a) return "Omagihu"
      var lines = [a.summary]
      if (a.reviews > 0) lines.push(a.reviews + " reviews requested")
      if (a.brokenPrs > 0) lines.push(a.brokenPrs + " of your PRs failing or sent back")
      if (a.unread > 0) lines.push(a.unread + " unread")
      if (a.reposAtRisk > 0) lines.push(a.reposAtRisk + " repos with local work, " + a.unpushedTotal + " unpushed commits")
      return "Omagihu\n" + lines.join("\n")
    }
    onPressed: function(b) {
      if (root.opened) root.close()
      else root.open()
    }
  }

  KeyboardPanel {
    id: panel
    anchorItem: button
    owner: root
    bar: root.bar
    open: root.opened
    focusTarget: keyCatcher
    contentWidth: panel.fittedContentWidth(Style.space(560))
    // The card grows with its content up to the screen; past that the content
    // scrolls rather than painting through the border.
    contentHeight: panel.fittedContentHeight(contentCol.implicitHeight, Style.space(820))

    // Every key the panel answers to arrives here first, before any focused
    // control, which is what lets a bare letter mean something. A form sets
    // blocked and the catcher stands aside so typing is just typing.
    PanelKeyCatcher {
      id: keyCatcher
      anchors.fill: parent
      blocked: !!root.activeView && root.activeView.formFocused === true

      onCloseRequested: {
        // A form is the innermost thing on screen, so Escape puts that away
        // first and only closes the card once there is nothing left inside it.
        if (root.activeView && root.activeView.formOpen === true)
          root.activeView.cancelForm()
        else root.close()
      }
      onTabRequested: function (direction) { root.switchPanel(direction) }
      onMoveRequested: function (dx, dy) { root.moveCursor(dx, dy) }
      onActivateRequested: root.activateCursor()
      onDeleteRequested: {
        // x removes, but only where there is something to remove.
        if (root.view === "alerts" && root.activeView && root.cursor >= 0)
          root.activeView.deleteRow(root.cursor)
      }

      // Omarchy is keyboard first, so everything the panel does has a key and
      // the mouse is a convenience rather than the only way in.
      onTextKey: function (t) {
        switch (String(t).toLowerCase()) {
        case "d":
          root.setView("dashboard")
          break
        case "c":
          root.setView("repos")
          break
        case "a":
          root.setView(root.view === "alerts" ? "dashboard" : "alerts")
          break
        case "s":
          root.setView(root.view === "settings" ? "dashboard" : "settings")
          break
        case "r":
          root.refreshNow()
          // On the alerts board a refresh also re-reads the catalogue and who
          // is there to be woken.
          if (root.view === "alerts") root.loadAlertsData()
          break
        case "m":
          root.toggleMonitoring()
          break
        case "n":
          if (root.view === "alerts" && root.activeView) root.activeView.beginAdd()
          break
        }
      }
      Flickable {
        id: flick
        anchors.fill: parent
        contentWidth: width
        contentHeight: contentCol.implicitHeight
        interactive: contentHeight > height
        boundsBehavior: Flickable.StopAtBounds
        clip: true

        // reveal scrolls just far enough for the band y..y+h of the column to
        // sit inside the viewport, with a little air around it.
        function reveal(y, h) {
          var pad = Style.space(8)
          var maxY = Math.max(0, contentHeight - height)
          if (maxY === 0) { contentY = 0; return }
          if (y < contentY + pad) contentY = Math.max(0, y - pad)
          else if (y + h > contentY + height - pad) contentY = Math.min(maxY, y + h - height + pad)
        }
        // revealItem does the same for anything anywhere inside the column.
        function revealItem(item) {
          if (!item) return
          var p = item
          while (p && p !== contentCol) p = p.parent
          if (!p) return
          var r = item.mapToItem(contentCol, 0, 0)
          reveal(r.y, item.height)
        }
        // A form field reached by Tab is kept in view the same way a cursor is.
        readonly property Item focused: Window.activeFocusItem
        onFocusedChanged: Qt.callLater(function () { flick.revealItem(flick.focused) })

      Column {
        id: contentCol
        anchors.left: parent.left
        anchors.right: parent.right
        anchors.top: parent.top
        spacing: Style.space(12)

        // ---------- header ----------
        Item {
          width: parent.width
          implicitHeight: Math.max(titleCol.implicitHeight, headerActions.implicitHeight)

          Column {
            id: titleCol
            anchors.left: parent.left
            anchors.right: headerActions.left
            anchors.rightMargin: Style.space(10)
            anchors.verticalCenter: parent.verticalCenter
            spacing: Style.space(2)

            Text {
              textFormat: Text.PlainText
              text: "OMAGIHU"
              color: root.foreground
              font.family: root.fontFamily
              font.pixelSize: Style.font.title
              font.bold: true
            }

            Text {
              textFormat: Text.PlainText
              text: {
                if (root.helperMissing) return "NOT BUILT"
                if (!root.snap) return "CONNECTING"
                if (!root.monitoring) return "ASLEEP · NOTHING LEAVES THIS MACHINE"
                return String(root.attention ? root.attention.summary : "").toUpperCase()
              }
              color: root.level === "urgent" ? Commons.Color.urgent : Util.alpha(root.foreground, 0.6)
              font.family: root.fontFamily
              font.pixelSize: Style.font.caption
              font.bold: true
              font.letterSpacing: 1.2
            }
          }

          RowLayout {
            id: headerActions
            anchors.right: parent.right
            anchors.verticalCenter: parent.verticalCenter
            spacing: Style.space(6)

            Button {
              text: "Refresh"
              tooltipText: "Refresh now  (r)"
              iconText: root.iconRefresh
              foreground: root.foreground
              accent: Commons.Color.accent
              fontFamily: root.fontFamily
              fontSize: Style.font.caption
              bordered: true
              onClicked: root.refreshNow()
            }
          }
        }

        // ---------- navigation. The two places you go to read something are
        // named; the two you go to act are glyphs on the right edge, so the row
        // does not grow a tab every time the plugin does. ----------
        Item {
          width: parent.width
          visible: !root.helperMissing
          height: Math.max(tabs.height, navIcons.height)

          ButtonGroup {
            id: tabs
            anchors.left: parent.left
            anchors.verticalCenter: parent.verticalCenter
            options: [
              { value: "dashboard", label: "Dashboard", tooltip: "Dashboard  (d)" },
              { value: "repos", label: "Repositories", tooltip: "Checkouts  (c)" }
            ]
            value: root.view
            foreground: root.foreground
            accent: Commons.Color.accent
            fontFamily: root.fontFamily
            onChanged: function(v) { root.setView(v) }
          }

          Row {
            id: navIcons
            anchors.right: parent.right
            anchors.verticalCenter: parent.verticalCenter
            spacing: Style.space(14)

            // The bell turns urgent for the one state that makes a watch a lie:
            // armed, with nothing running to watch it.
            Text {
              anchors.verticalCenter: parent.verticalCenter
              textFormat: Text.PlainText
              text: root.iconBell
              color: (!root.monitoring && root.armedCount > 0) ? Commons.Color.urgent : root.foreground
              opacity: root.view === "alerts" ? 1.0 : (bellHover.hovered ? 0.8 : 0.45)
              font.family: root.fontFamily
              font.pixelSize: Style.font.icon

              HoverHandler { id: bellHover; cursorShape: Qt.PointingHandCursor }
              TapHandler {
                onTapped: root.setView(root.view === "alerts" ? "dashboard" : "alerts")
              }
              PanelToolTip {
                visible: bellHover.hovered
                text: {
                  if (root.view === "alerts") return "Back to the dashboard  (a)"
                  if (!root.monitoring && root.armedCount > 0)
                    return "Alerts: " + root.armedCount + " armed, nothing watching  (a)"
                  if (root.armedCount > 0) return "Alerts: " + root.armedCount + " armed  (a)"
                  return "Alerts  (a)"
                }
              }

              // A small mark rather than a number: the count is on the board, and
              // the glyph has no room for it.
              Rectangle {
                visible: root.armedCount > 0 && root.view !== "alerts"
                anchors.right: parent.right
                anchors.top: parent.top
                anchors.rightMargin: -Style.space(2)
                anchors.topMargin: -Style.space(1)
                width: Style.space(5)
                height: width
                radius: width / 2
                color: root.monitoring ? Commons.Color.accent : Commons.Color.urgent
              }
            }

            Text {
              anchors.verticalCenter: parent.verticalCenter
              textFormat: Text.PlainText
              text: root.iconCog
              color: root.foreground
              opacity: root.view === "settings" ? 1.0 : (cogHover.hovered ? 0.8 : 0.45)
              font.family: root.fontFamily
              font.pixelSize: Style.font.icon

              HoverHandler { id: cogHover; cursorShape: Qt.PointingHandCursor }
              TapHandler {
                onTapped: root.setView(root.view === "settings" ? "dashboard" : "settings")
              }
              PanelToolTip {
                visible: cogHover.hovered
                text: root.view === "settings" ? "Back to the dashboard  (s)" : "Settings  (s)"
              }
            }
          }
        }

        PanelSeparator { width: parent.width; visible: !root.helperMissing }

        // ---------- built, but behind the source ----------
        // A banner rather than a takeover: the dashboard below it is still
        // correct as far as the old binary goes, and blanking it to report
        // staleness would cost more than it tells.
        Column {
          width: parent.width
          visible: root.helperStale && !root.helperMissing
          spacing: Style.space(6)

          Text {
            textFormat: Text.PlainText
            width: parent.width
            wrapMode: Text.WordWrap
            text: "The helpers were built before the source they came from. "
                + "Updating the plugin fetches the code but does not compile it, "
                + "so anything added since the last build is missing here."
            color: Commons.Color.accent
            font.family: root.fontFamily
            font.pixelSize: Style.font.body
          }

          Button {
            text: "Rebuild and restart"
            iconText: root.iconRefresh
            bordered: true
            foreground: root.foreground
            accent: Commons.Color.accent
            fontFamily: root.fontFamily
            fontSize: Style.font.body
            onClicked: root.runRebuild()
          }

          Text {
            textFormat: Text.PlainText
            width: parent.width
            wrapMode: Text.WordWrap
            text: "This compiles in a terminal and then restarts the shell, which is "
                + "what swaps the running daemon for the one just built."
            color: Util.alpha(root.foreground, 0.6)
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
          }

          PanelSeparator { width: parent.width }
        }

        // ---------- not built yet ----------
        Column {
          width: parent.width
          visible: root.helperMissing
          spacing: Style.space(6)

          Text {
            textFormat: Text.PlainText
            width: parent.width
            wrapMode: Text.WordWrap
            text: "The helper binaries are not built. Omagihu ships source only, so the "
                  + "plugin is compiled once after install:"
            color: root.foreground
            font.family: root.fontFamily
            font.pixelSize: Style.font.body
          }

          Button {
            text: "Build and set up"
            iconText: root.iconRefresh
            bordered: true
            foreground: root.foreground
            accent: Commons.Color.accent
            fontFamily: root.fontFamily
            fontSize: Style.font.body
            onClicked: root.runBuildAndInstall()
          }

          Text {
            textFormat: Text.PlainText
            width: parent.width
            wrapMode: Text.WordWrap
            text: "This opens a terminal, compiles the helpers, asks which directories "
                + "hold your checkouts, and starts the service. Or do it by hand:"
            color: Util.alpha(root.foreground, 0.6)
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
          }

          Text {
            textFormat: Text.PlainText
            text: "  cd " + root.pluginDir + "\n  make && ./bin/omagihu-setup install"
            color: Commons.Color.accent
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
          }
        }

        // ---------- the active tab ----------
        Loader {
          id: viewLoader
          width: parent.width
          active: !root.helperMissing
          sourceComponent: {
            if (root.view === "repos") return reposComponent
            if (root.view === "alerts") return alertsComponent
            if (root.view === "settings") return settingsComponent
            return dashboardComponent
          }
        }

        Text {
          textFormat: Text.PlainText
          width: parent.width
          wrapMode: Text.WordWrap
          visible: root.lastError !== "" && !root.helperMissing
          text: root.lastError
          color: Commons.Color.urgent
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
        }
      }
      }

      // The scroll mark, shown only while there is more than fits. It sits in the
      // card's padding just inside the border, so it never crowds the rows.
      Rectangle {
        anchors.right: parent.right
        anchors.rightMargin: -(panel.padding - Style.space(3))
        width: Style.space(2)
        radius: width / 2
        visible: flick.contentHeight > flick.height
        y: flick.visibleArea.yPosition * flick.height
        height: Math.max(Style.space(16), flick.visibleArea.heightRatio * flick.height)
        color: Commons.Color.popups.text
        opacity: 0.3
      }
    }
  }

  Component {
    id: dashboardComponent
    DashboardView {
      owner: root
      snap: root.snap
    }
  }

  Component {
    id: reposComponent
    ReposView {
      owner: root
      snap: root.snap
    }
  }

  Component {
    id: alertsComponent
    AlertsView {
      owner: root
      snap: root.snap
    }
  }

  Component {
    id: settingsComponent
    SettingsView {
      owner: root
      snap: root.snap
    }
  }
}
