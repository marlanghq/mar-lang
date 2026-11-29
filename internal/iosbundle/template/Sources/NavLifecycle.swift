// The navigation-lifecycle harness, DEBUG only: one script driven against the
// live app (MAR_NAV_LIFECYCLE), and what each step left on screen.

import Foundation

#if DEBUG
/// Drives one navigation script against the LIVE app and prints what each
/// step left on screen. Off unless MAR_NAV_LIFECYCLE names a script.
///
/// This is the iOS half of the navigation-lifecycle check that
/// internal/jsserve/nav_lifecycle_test.go runs against runtime.js: same
/// program (navfixture.Source), same steps, same expected strings. Until
/// it existed, ADR-0009 was verified on the web by a test and on iOS by a
/// person clicking, which is not a thing you can put in a suite.
///
/// It has to run in a launched app, and that is not laziness about the
/// setup. On iOS nothing in the runtime tracks the navigation stack: each
/// entry of the NavigationStack builds its own MarPageHost whose @State
/// gives it its own PageRuntime, and popping destroys that host while the
/// one underneath was never torn down. The rule "a push re-inits and Back
/// restores" IS SwiftUI's view identity. A harness that stood in for
/// SwiftUI would be testing the stand-in.
///
/// So the driver only pokes and reads: it moves the app through
/// AppContext: the same calls Nav.push, Nav.replace and a Back gesture
/// make: waits for SwiftUI to settle, and reports what the mounted pages
/// are showing.
@MainActor
enum NavLifecycle {
    static func run(_ script: String) async {
        let d = NavDriver()
        await d.settle()
        var known = await stackScripts(d, script)
        if !known { known = await storeScripts(d, script) }
        if !known { known = await subscriptionScripts(d, script) }
        guard known else {
            print("[mar] NAV UNKNOWN SCRIPT \(script)")
            return
        }
        print("[mar] NAV \(d.seen.joined(separator: " "))")
        print("[mar] NAV DONE")
    }

    /// Pushes, replaces and sheets: what each page shows as the stack moves.
    private static func stackScripts(_ d: NavDriver, _ script: String) async -> Bool {
        switch script {
        case "push":
            d.note("mount")
            d.bump(); d.bump()
            await d.settle()
            d.note("bumped")

            d.ctx.navigate(path: "/b", replace: false)
            await d.settle()
            d.note("push-b")

            // What the Back button and the swipe-back gesture both do: drop
            // the top entry. StackShell's binding writes exactly this.
            d.ctx.stack.removeLast()
            await d.settle()
            d.note("back-a")

            d.ctx.navigate(path: "/b", replace: false)
            await d.settle()
            d.ctx.navigate(path: "/a", replace: false)
            await d.settle()
            d.note("push-a")

        case "replace":
            d.bump(); d.bump()
            await d.settle()
            d.seen.append(d.counter(d.topRuntime()))
            d.ctx.navigate(path: "/b", replace: true)
            await d.settle()
            d.seen.append(d.counter(d.topRuntime()))

        case "sheet":
            d.bump(); d.bump()
            await d.settle()
            d.noteBoth("start")

            d.ctx.navigate(path: "/s", replace: false)
            await d.settle()
            d.noteBoth("presented")

            d.ctx.stack.removeLast()
            await d.settle()
            d.noteBoth("dismissed")

            d.ctx.navigate(path: "/s", replace: false)
            await d.settle()
            d.noteBoth("reopened")

        // parity.SheetsSource: a sheet that opens another sheet. The second
        // starts fresh, and its own Done closes it to find the first as it
        // was left. Read by entry: the sheet on screen has to be the page
        // built for the entry on top.
        case "sheets":
            func noteSheets(_ label: String) {
                let root = d.counter(MarLiveRuntimes.stack.first)
                let sheet = MarPresentation.current == nil ? "-" : d.counter(d.onScreen())
                d.seen.append("\(label):root=\(root),sheet=\(sheet)")
            }
            try? await Task.sleep(nanoseconds: 800_000_000)
            noteSheets("start")
            d.ctx.navigate(path: "/s", replace: false)
            try? await Task.sleep(nanoseconds: 800_000_000)
            d.press("bump")
            await d.settle()
            noteSheets("s1")
            d.press("more")
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            noteSheets("s2")
            d.press("done")
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            noteSheets("back")
            d.press("bump")
            await d.settle()
            noteSheets("bumped")
            d.press("done")
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            noteSheets("closed")

        // parity.SharedWrapSource: every nesting of Page.sheet and
        // Page.withShared, and a page that reads two stores. The root is the
        // page under the sheets, or the page on top when none is presented.
        case "shared-wrap":
            func noteWrap(_ label: String) {
                let presented = MarPresentation.current != nil
                let root = presented ? d.counter(MarLiveRuntimes.stack.first) : d.counter(d.onScreen())
                let sheet = presented ? d.counter(d.onScreen()) : "-"
                d.seen.append("\(label):root=\(root),sheet=\(sheet)")
            }
            func open(_ path: String) async {
                d.ctx.navigate(path: path, replace: false)
                try? await Task.sleep(nanoseconds: 900_000_000)
            }
            func close() async {
                d.ctx.stack.removeLast()
                try? await Task.sleep(nanoseconds: 1_000_000_000)
            }
            try? await Task.sleep(nanoseconds: 800_000_000)
            noteWrap("start")
            await open("/p")
            noteWrap("p")
            d.press("hit-a")
            await d.settle()
            noteWrap("p-hit")
            await close()
            await open("/l")
            noteWrap("l")
            await close()
            await open("/k")
            noteWrap("k")
            await close()
            await open("/t")
            noteWrap("t")
            d.press("hit-a")
            await d.settle()
            noteWrap("hit-a")
            d.press("hit-b")
            await d.settle()
            noteWrap("hit-b")

        // parity.SharedWrapSource's R, on a fresh launch: both stores hand
        // Device.watch the same tagger and R reads store A twice. The wait
        // lets the launch's own didBecomeActive pass before anything listens.
        case "shared-subs":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.ctx.navigate(path: "/r", replace: false)
            await d.settle()
            d.seen.append("r:root=\(d.counter(d.onScreen()))")

        default:
            return false
        }
        return true
    }

    /// Stores, the device, the program loaded again, names and held sounds.
    private static func storeScripts(_ d: NavDriver, _ script: String) async -> Bool {
        switch script {
        // parity.StoreLifeSource: the store watching the device is handed it
        // once, whatever pages come and go; the store a page only writes to
        // ran its init Cmd; and T, the page the sheet is presented over,
        // keeps ticking behind it (ADR 0041).
        case "store-life":
            func noteTop(_ label: String) { d.seen.append("\(label):\(d.counter(d.onScreen()))") }
            func ticks(_ runtime: PageRuntime?) -> Int {
                Int(d.counter(runtime).split(separator: "=").last ?? "") ?? -1
            }
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.ctx.navigate(path: "/c", replace: false)
            await d.settle()
            noteTop("c")
            d.ctx.navigate(path: "/p", replace: false)
            await d.settle()
            noteTop("p")
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            noteTop("back-c")
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            d.ctx.navigate(path: "/c", replace: false)
            await d.settle()
            noteTop("c-again")
            d.ctx.navigate(path: "/b", replace: false)
            await d.settle()
            noteTop("b")
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            d.ctx.navigate(path: "/t", replace: false)
            try? await Task.sleep(nanoseconds: 900_000_000)
            let before = ticks(d.onScreen())
            d.ctx.navigate(path: "/s", replace: false)
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.ctx.stack.removeLast()
            let after = ticks(d.onScreen())
            d.seen.append("t-under-sheet:" + (before >= 0 && after - before <= 1 ? "frozen" : "ticking"))

        // parity.HaltSource: while H, which fails to draw, is on top nothing
        // runs, the store's clock included; Back leaves it, and the program
        // runs again from N, whose store is not handed the device it has.
        case "halt":
            func storeTicks() -> Int {
                guard let runtime = d.onScreen(), let view = runtime.currentView() else { return -1 }
                let piece = AppViewModel.visibleText(view).components(separatedBy: " ¦ ").first { $0.hasPrefix("T=") }
                return piece.flatMap { Int($0.dropFirst(2)) } ?? -1
            }
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.seen.append("n:\(d.counter(d.onScreen()))")
            let before = storeTicks()
            d.ctx.navigate(path: "/h", replace: false)
            try? await Task.sleep(nanoseconds: 800_000_000)
            d.seen.append("h:\(d.counter(d.onScreen()))")
            d.ctx.stack.removeLast()
            let after = storeTicks()
            d.seen.append("behind-failure:" + (before >= 0 && after - before <= 1 ? "quiet" : "ticking"))
            await d.settle()
            d.seen.append("back:\(d.counter(d.onScreen()))")
            d.press("bump")
            await d.settle()
            d.seen.append("bump:\(d.counter(d.onScreen()))")

        // parity.DeviceSource: the system appearance turns dark while the app
        // runs (the test switches it when asked), and the page watching the
        // device is handed the new record once.
        case "device-dark":
            func shown() -> String {
                guard let runtime = d.onScreen(), let view = runtime.currentView() else { return "-" }
                let mode = AppViewModel.visibleText(view).components(separatedBy: " ¦ ").first { $0.hasPrefix("M=") } ?? "-"
                return "\(d.counter(runtime)) \(mode)"
            }
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.seen.append("start:" + shown())
            print("[mar] NAV ASK appearance dark")
            try? await Task.sleep(nanoseconds: 3_000_000_000)
            d.seen.append("dark:" + shown())

        // parity.DeviceSource: the appearance turns dark while the sheet S is
        // over N. N keeps watching behind it (ADR 0041) and is handed the new
        // record there, once; closing S hands it nothing more.
        case "device-dark-sheet":
            func shown(_ runtime: PageRuntime?) -> String {
                guard let runtime, let view = runtime.currentView() else { return "-" }
                let mode = AppViewModel.visibleText(view).components(separatedBy: " ¦ ").first { $0.hasPrefix("M=") } ?? "-"
                return "\(d.counter(runtime)) \(mode)"
            }
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.seen.append("start:" + shown(d.onScreen()))
            d.ctx.navigate(path: "/s", replace: false)
            try? await Task.sleep(nanoseconds: 900_000_000)
            print("[mar] NAV ASK appearance dark")
            try? await Task.sleep(nanoseconds: 3_000_000_000)
            d.seen.append("dark-under-sheet:" + shown(d.live("/")))
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            d.seen.append("closed:" + shown(d.onScreen()))

        // parity.OrderSource: the gate's init sends the app on to B, and the
        // stores' init Cmds run after B's init, the first screen.
        case "order":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            let order = d.onScreen()?.currentView().flatMap { view in
                AppViewModel.visibleText(view).components(separatedBy: " ¦ ").first { $0.hasPrefix("order:") }
            }
            d.seen.append(order ?? "-")

        // parity.ReloadSource: the program the test's server answers with,
        // a while after launch, is the developer's reload; the page and the
        // store are handed the device again.
        case "reload":
            func shown() -> String {
                guard let runtime = d.onScreen(), let view = runtime.currentView() else { return "-" }
                let pieces = AppViewModel.visibleText(view).components(separatedBy: " ¦ ")
                let page = pieces.first { $0.hasPrefix("N=") } ?? "-"
                let store = pieces.first { $0.hasPrefix("C=") } ?? "-"
                return "\(page) \(store)"
            }
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.seen.append("mount:" + shown())
            try? await Task.sleep(nanoseconds: 4_000_000_000)
            d.seen.append("reloaded:" + shown())

        // parity.NamesSource: the program the test's server answers with
        // declares the two stores the other way round. Each keeps its own
        // model, on the page on screen and on /b, built after the reload.
        case "names":
            func shown() -> String {
                guard let runtime = d.onScreen(), let view = runtime.currentView() else { return "-" }
                let pieces = AppViewModel.visibleText(view).components(separatedBy: " ¦ ")
                let left = pieces.first { $0.hasPrefix("L=") } ?? "-"
                let right = pieces.first { $0.hasPrefix("R=") } ?? "-"
                return "\(left) \(right)"
            }
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.seen.append("mount:" + shown())
            try? await Task.sleep(nanoseconds: 4_000_000_000)
            d.seen.append("reloaded:" + shown())
            d.ctx.navigate(path: "/b", replace: false)
            await d.settle()
            d.seen.append("pushed:" + shown())

        // parity.CodeSource: see codeScript.
        case "code":
            await codeScript(d) { label in
                d.seen.append("\(label):\(d.counter(d.onScreen()))")
            }

        // parity.HeldSource: the page and the store hold the same glide at two
        // pitches; the node they share plays the page's, at the start and
        // after a render hands it both again.
        case "held":
            func pitch() -> String { MarSound.shared.heldPitches.map { String(Int($0)) }.joined(separator: ",") }
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.seen.append("held:" + pitch())
            d.press("bump")
            await d.settle()
            d.seen.append("bumped:" + pitch())

        default:
            return false
        }
        return true
    }

    /// Page and store subscriptions, routes answering, and the page a sheet
    /// is presented over.
    private static func subscriptionScripts(_ d: NavDriver, _ script: String) async -> Bool {
        switch script {
        // parity.HaltSource's K: its own subscriptions fail once armed, so it
        // cannot be shown, and Back leaves it for N, which can.
        case "page-subs":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.ctx.navigate(path: "/k", replace: false)
            await d.settle()
            d.seen.append("k:\(d.counter(d.onScreen()))")
            d.press("arm")
            await d.settle()
            d.seen.append("armed:\(d.counter(d.onScreen()))")
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.seen.append("back:\(d.counter(d.onScreen()))")

        // parity.HaltSource's `broken` store: once its subscriptions fail, the
        // page on top cannot be shown, and neither can the one Back reaches.
        case "store-subs":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.ctx.navigate(path: "/p", replace: false)
            await d.settle()
            d.seen.append("p:\(d.counter(d.onScreen()))")
            d.press("arm")
            await d.settle()
            d.seen.append("armed:\(d.counter(d.onScreen()))")
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.seen.append("back:\(d.counter(d.onScreen()))")

        // The presented entry changes in place: S comes off and N goes on in
        // one turn, so the sheet never closes. What it shows has to be N's
        // own page, not S's page kept in the slot.
        case "sheets-swap":
            func noteSheets(_ label: String) {
                let root = d.counter(MarLiveRuntimes.stack.first)
                let sheet = MarPresentation.current == nil ? "-" : d.counter(d.onScreen())
                d.seen.append("\(label):root=\(root),sheet=\(sheet)")
            }
            try? await Task.sleep(nanoseconds: 800_000_000)
            d.ctx.navigate(path: "/s", replace: false)
            try? await Task.sleep(nanoseconds: 800_000_000)
            d.press("bump")
            await d.settle()
            noteSheets("s")
            d.ctx.stack.removeLast()
            d.ctx.navigate(path: "/n", replace: false)
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            noteSheets("swapped")
            d.press("bump")
            await d.settle()
            noteSheets("bumped")

        case "sheet-cold", "sheet-cold-nested":
            // Seeded before the first render (see runProgramSync), so this is
            // what a shared link or a relaunch lands on.
            d.noteBoth("cold")

        // parity.SubsSource: what each page is handed by the device when it
        // is shown. The landing page watches nothing, and the wait lets the
        // launch's own didBecomeActive pass before any page listens, so every
        // count below is a page's own.
        //
        // After Back the wait is the pop animation's: whether SwiftUI
        // unmounted the covered page and mounts it again when the animation
        // ends, or kept it mounted, it must end up handed nothing new.
        case "subs-push":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.note("start")
            d.ctx.navigate(path: "/a", replace: false)
            await d.settle()
            d.note("push-a")
            d.ctx.navigate(path: "/b", replace: false)
            await d.settle()
            d.note("push-b")
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            d.note("back-a")
            d.ctx.navigate(path: "/b", replace: false)
            await d.settle()
            d.note("push-b-again")
            d.ctx.navigate(path: "/a", replace: true)
            await d.settle()
            d.note("replace-a")

        // parity.RouteSource: A's update pushes B and asks for a value in one
        // go. The value is A's: after Back, A shows it and B never saw it.
        case "route-batch":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.note("start")
            d.bump()
            await d.settle()
            d.note("after-go")
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            d.note("back-a")

        // parity.RouteSource: T, on screen, pushes B and then C in one
        // update. Both pushes run, so the stack ends on C, and Back shows B.
        case "route-twice":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.ctx.navigate(path: "/t", replace: false)
            await d.settle()
            d.note("on-t")
            d.bump()
            await d.settle()
            d.note("after-twice")
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            d.note("back")

        // parity.RouteSource: R opens the sheet S and its value arrives while
        // S is over it. R is the page S is presented over, so it keeps
        // running (ADR 0041): its timer starts right then, behind S, and R
        // draws the tick there.
        case "route-sheet-subs":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.ctx.navigate(path: "/r", replace: false)
            await d.settle()
            d.note("on-r")
            d.bump()
            await d.settle()
            try? await Task.sleep(nanoseconds: 600_000_000)
            d.seen.append("covered:\(d.counter(d.live("/r")))")
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            d.note("closed")

        // parity.BeneathSource: A's value arrives while the sheet S is over
        // it (ADR 0041). A takes it and draws it behind S; the sound it asks
        // for plays and the push it asks for is refused, so S stays and
        // closing it finds A. The refusals are counted as the web's test
        // counts its warnings.
        case "beneath-effects":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.note("start")
            d.press("load")
            try? await Task.sleep(nanoseconds: 900_000_000)
            let sheet = MarPresentation.current == nil ? "-" : d.counter(d.onScreen())
            d.seen.append("beneath:root=\(d.counter(d.live("/"))),sheet=\(sheet)")
            let refused = MarDispatcher.shared.refusals
            d.seen.append("sound-refused=\(refused.filter { $0 == "Sound.play" }.count)")
            d.seen.append("nav-refused=\(refused.filter { $0 == "Nav.push" }.count)")
            d.ctx.stack.removeLast()
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            d.note("closed")

        // parity.BeneathSource: a key pressed while S is over A reaches S
        // and never A. Pressed through KeyboardHub, past the hardware the
        // simulator does not have, so what is checked is where the key goes.
        case "beneath-keys":
            func keys(_ runtime: PageRuntime?) -> Int {
                guard let runtime, let view = runtime.currentView() else { return -1 }
                let piece = AppViewModel.visibleText(view).components(separatedBy: " ¦ ").first { $0.hasPrefix("keys=") }
                return piece.flatMap { Int($0.dropFirst(5)) } ?? -1
            }
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.ctx.navigate(path: "/s", replace: false)
            try? await Task.sleep(nanoseconds: 900_000_000)
            let a0 = keys(d.live("/")), s0 = keys(d.onScreen())
            KeyboardHub.shared.simulate("KeyA", pressed: true)
            await d.settle()
            KeyboardHub.shared.simulate("KeyA", pressed: false)
            await d.settle()
            let a1 = keys(d.live("/")), s1 = keys(d.onScreen())
            d.seen.append("a-keys-moved=" + (a0 < 0 ? "unread" : String(a1 != a0)))
            d.seen.append("s-keys-moved=" + (s0 < 0 ? "unread" : String(s1 > s0)))

        // Pushing K makes SwiftUI mount P again. K's init message still goes
        // to K, the page that ran the effect, whoever mounted last.
        case "subs-remount":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.note("start")
            d.ctx.navigate(path: "/p", replace: false)
            await d.settle()
            d.ctx.navigate(path: "/l", replace: false)
            await d.settle()
            d.bump()
            await d.settle()
            d.ctx.navigate(path: "/k", replace: false)
            await d.settle()
            d.note("push-k")

        // K first, straight from the landing page: its init arms it in the
        // same turn its store's source starts, and with no covered page under
        // it that SwiftUI could mount again and hand its init's message to.
        case "subs-shared":
            try? await Task.sleep(nanoseconds: 1_000_000_000)
            d.note("start")
            d.ctx.navigate(path: "/k", replace: false)
            await d.settle()
            d.note("push-k")
            d.ctx.navigate(path: "/p", replace: true)
            await d.settle()
            d.note("replace-p")
            d.ctx.navigate(path: "/l", replace: false)
            await d.settle()
            d.note("push-l")
            d.bump()
            await d.settle()
            d.note("armed")

        default:
            return false
        }
        return true
    }

    /// parity.CodeSource: two pages and a sheet on the stack, each tapped,
    /// and then the program the test's server answers with, a while after
    /// launch, changes the code of all three. The sheet on top and the two
    /// pages under it run the new code, as the pages the web builds again on a
    /// reload do. `shown` notes what the page on top shows.
    @MainActor
    private static func codeScript(_ d: NavDriver, shown: (String) -> Void) async {
        let ctx = AppContext.shared
        // A tap on the page on top, then what it shows.
        func tap(_ label: String) async {
            d.press("bump")
            await d.settle()
            shown(label)
        }
        // A push, or Back with no path.
        func move(to path: String?) async {
            if let path { ctx.navigate(path: path, replace: false) } else { ctx.stack.removeLast() }
            await d.settle()
        }
        d.press("bump")
        await tap("mount")
        await move(to: "/b")
        await tap("b")
        await move(to: "/c")
        await tap("c")
        try? await Task.sleep(nanoseconds: 6_000_000_000)
        shown("reloaded")
        await move(to: nil)
        shown("back-b")
        await tap("bump-b")
        await move(to: nil)
        shown("back-a")
        await tap("bump-a")
    }
}

/// The harness's hands and eyes: it reads what the mounted pages show and
/// taps what they offer, and keeps the notes the run prints (`seen`).
@MainActor
final class NavDriver {
    let ctx = AppContext.shared

    // SwiftUI rebuilds on the run loop, so every step has to hand control
    // back before the next read. This is a wait, not a poll, because the
    // thing being waited on (mount/unmount having run) is exactly what is
    // under test: polling until it looked right would hide a page that
    // mounts late.
    func settle() async {
        try? await Task.sleep(nanoseconds: 300_000_000)
    }

    // The counter a page is showing, read from the Mar view the way the
    // renderer would. "-" means nothing is there, which is a real answer:
    // it is what a dismissed sheet should report.
    // The fixture's page labels. Named once so adding a page to the
    // fixture cannot silently start reporting "?" for it, which is how
    // the nested-sheet case first read as a runtime bug.
    let parity: Set<Character> = ["A", "B", "C", "S", "N", "P", "L", "K", "R", "T"]
    // A page that failed to draw shows its failure (MarPageHost).
    func counter(_ runtime: PageRuntime?) -> String {
        guard let runtime, !runtime.halted, let view = runtime.currentView() else { return "-" }
        for piece in AppViewModel.visibleText(view).components(separatedBy: " ¦ ") {
            let parts = piece.components(separatedBy: "=")
            if parts.count == 2, let head = parts.first?.first,
               parity.contains(head), Int(parts[1]) != nil {
                return piece
            }
        }
        return "?"
    }

    // The live page for a route: the most recent mounted runtime with
    // that path.
    //
    // Not "the last thing that mounted", which is the obvious reading and
    // is wrong. A pop destroys the pushed host, but `onDisappear`, and so
    // `unmount`: lands only after the pop animation finishes, so for a
    // few hundred milliseconds the page being dismissed is still the most
    // recently mounted one. Reading it made Back look like it had shown
    // the wrong screen when the app was doing the right thing.
    //
    // Asking by route removes the race instead of sleeping past it: the
    // answer is a function of navPath, which moves synchronously. It keeps
    // every failure the naive version could catch: a Back that re-inits
    // finds a NEW runtime at that path (counter 0), and a push that reused
    // a model finds the OLD one (counter still 2).
    //
    // Most recent, not first: after /a → /b → /a two runtimes answer to
    // "/a", and the one on top is the one the user is looking at.
    func live(_ path: String?) -> PageRuntime? {
        guard let path else { return nil }
        return MarLiveRuntimes.stack.last { $0.path == path }
    }

    // A pushed stack keeps the screen underneath mounted too, so "more
    // than one page is alive" does NOT mean one is presented.
    //
    // And the route table cannot answer it either: asking it whether the
    // top path is a sheet route only says what the shell was SUPPOSED to
    // do. A shell that resolved the route correctly and then pushed it
    // would pass that check while showing the wrong thing (found by
    // sabotage, not by review). So the answer comes from the shell: it
    // publishes what it presented as it renders.
    func presented() -> PageRuntime? {
        guard let top = MarPresentation.current else { return nil }
        return live(top)
    }

    func topRuntime() -> PageRuntime? { live(ctx.navPath.last) }

    // The page on screen, by ENTRY: the runtime built for the entry on
    // top of the stack. By path, a shell that kept showing the page that
    // was there before would still find a runtime to answer for it.
    func onScreen() -> PageRuntime? {
        guard let top = ctx.stack.last else { return nil }
        return MarLiveRuntimes.stack.last { $0.entry == top.id }
    }

    // A tap on the button with this label on the screen on top: the web
    // driver clicks the same label in the same place.
    func press(_ label: String) {
        guard let runtime = onScreen(), let view = runtime.currentView(),
              let msg = AppViewModel.buttonMessage(view, labeled: label) else { return }
        runtime.dispatch(msg)
    }

    // One tap on whatever the screen offers first: the same thing the
    // web driver does by clicking the button it finds by label.
    func bump() {
        guard let runtime = topRuntime(), let view = runtime.currentView(),
              let msg = AppViewModel.firstMessage(view) else { return }
        runtime.dispatch(msg)
    }

    var seen: [String] = []
    func note(_ label: String) {
        seen.append("\(label):\(counter(topRuntime()))")
    }
    // Both surfaces, every step. Reading only the top would pass on a
    // runtime that refused to present at all, and reading only the sheet
    // would miss the covered page being wiped.
    func noteBoth(_ label: String) {
        let root = counter(MarLiveRuntimes.stack.first)
        let sheet = presented().map { counter($0) } ?? "-"
        seen.append("\(label):root=\(root),sheet=\(sheet)")
    }
}
#endif
