// Top-level shell that wires DecodedPages to native navigation.
//
// A program declares its pages; the platform picks the chrome. The
// web has a URL bar, iOS does not, and what fits here today is:
//
//  - 1 public static page → mount it directly.
//  - anything else        → a NavigationStack.
//
// That choice is free to change per platform, or per device class.
// What is not free is the page lifecycle underneath it: whichever
// chrome is on top, one page is live at a time and which one comes
// from AppContext.navPath, so a move re-inits and Back restores
// (ADR-0009) exactly as the JS runtime does it.
//
// MarPageHost is the stable wrapper around PageRuntime that
// re-renders on Observable property reads and bridges click events
// to the runtime's dispatch().

import SwiftUI

struct MarPageHost: View {
    // Owned via @State so SwiftUI preserves the same PageRuntime
    // instance across parent re-renders. Critical correctness fix:
    // a background `program.json` refresh causes AppContext.pages
    // to be reassigned mid-flight, which makes the route view
    // rebuild with a freshly-constructed PageRuntime. As a plain
    // `let`, that fresh instance would replace the live one, but
    // .onAppear/.mount() wouldn't fire again (SwiftUI considers
    // the route's identity stable). The effects the live runtime ran
    // reply to it through a weak reference, so a replacement instance
    // would orphan every in-flight result and the UI would freeze
    // (e.g. "Working…" forever after Auth.verifyCode).
    //
    // With @State, the runtime survives re-renders. Navigation
    // between distinct paths still works because each entry in
    // NavigationStack's path is a fresh navigationDestination,
    // which produces a new MarPageHost, and @State is initialized
    // anew per path, so the new page gets its own PageRuntime.
    @State private var runtime: PageRuntime

    init(runtime: PageRuntime) {
        _runtime = State(initialValue: runtime)
    }

    var body: some View {
        Group {
            // A page that failed to draw takes no messages (ADR 0028), so its
            // failure stays the screen even when something it is drawn with
            // works again (a store's model): drawing it would show a screen
            // that does nothing.
            if runtime.halted, let err = runtime.lastError {
                failure(err)
            } else if let view = runtime.currentView() {
                if Self.isNativeContainer(view) {
                    // The root view is a `navigationStack`, `form`,
                    // `list`, or `centered`: each renders to a
                    // SwiftUI primitive that already provides its own
                    // scrolling and layout. Wrapping them in
                    // ScrollView+VStack would collapse Form/List to
                    // zero height (they measure against the
                    // container, and ScrollView's content height is
                    // intrinsic).
                    MarRenderer(view: view) { msg in
                        runtime.dispatch(msg)
                    }
                } else {
                    // Bare leaf or stack at the root: wrap in a
                    // ScrollView so long content is reachable.
                    //
                    // The page is a column at least as tall as the
                    // screen (ADR 0044), as on the web, so a root with
                    // `height fill` fills it. A ScrollView offers no
                    // height of its own, so the frame offers the screen's
                    // (idealHeight replaces the height it leaves open)
                    // and grows with content taller than that.
                    GeometryReader { screen in
                        ScrollView {
                            VStack(alignment: .leading, spacing: 0) {
                                MarRenderer(view: view) { msg in
                                    runtime.dispatch(msg)
                                }
                            }
                            .frame(maxWidth: .infinity,
                                   minHeight: max(screen.size.height - 32, 0),
                                   idealHeight: max(screen.size.height - 32, 0),
                                   alignment: .topLeading)
                            .layoutProbeBody()
                            .padding(16)
                        }
                    }
                }
            } else if let err = runtime.lastError {
                failure(err)
            } else {
                EmptyView()
            }
        }
        // A failure in `update`, a tagger or an effect leaves the app
        // running, so its message sits over the live screen instead of
        // replacing it, and goes away on the next dispatch that works.
        .safeAreaInset(edge: .bottom) {
            if runtime.lastErrorSite == .dispatch, let err = runtime.lastError {
                MarFailureView(kind: .dispatch, detail: err)
                    .padding(.horizontal, 12)
                    .padding(.bottom, 12)
            }
        }
        .navigationTitle(runtime.title.isEmpty ? runtime.path : runtime.title)
        .navigationBarTitleDisplayMode(.inline)
        .onAppear { runtime.mount() }
        .onDisappear { runtime.unmount() }
    }

    /// No view to draw, so the message IS the screen (ADR 0020). Back is
    /// offered only when the stack has something under this page: a cold
    /// launch has nothing to return to, and relaunching re-runs the `init`
    /// that just failed.
    private func failure(_ err: String) -> some View {
        MarFailureView(
            kind: AppContext.shared.navPath.isEmpty ? .stuck : .page,
            detail: err
        )
        .padding(16)
    }

    /// Whether the top-level view tag renders to a SwiftUI primitive
    /// that already provides scrolling + layout. Updated when adding
    /// new container tags to the UI vocabulary.
    private static func isNativeContainer(_ view: MarView) -> Bool {
        switch view.tag {
        case "navigationStack", "form", "uiList", "centered":
            return true
        case "canvas":
            // A full-bleed game surface: MarCanvasView is a GeometryReader
            // that fills its container and reports that box via watchSize.
            // Wrapping it in the ScrollView+VStack branch below would
            // collapse the GeometryReader to its ~10pt ideal height (the
            // classic "GeometryReader inside a ScrollView" trap), which
            // rendered the whole game as a thin strip at the top. Render it
            // directly so it takes the full content area.
            return true
        default:
            return false
        }
    }
}

/// One-page shell: a NavigationStack so the title bar shows up
/// consistently with the multi-page case.
struct MarSinglePageView: View {
    let page: DecodedPage

    var body: some View {
        NavigationStack {
            MarPageHost(runtime: PageRuntime(page: page))
        }
    }
}
