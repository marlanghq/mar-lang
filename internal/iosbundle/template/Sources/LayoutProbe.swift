// The layout harness, DEBUG only: the box SwiftUI gave each view of a page
// (MAR_LAYOUT_PROBE), read the same way the web half reads the browser's.

import SwiftUI

#if DEBUG
/// Opens each page MAR_LAYOUT_PROBE names, one after the other, and prints
/// the box every view of it was given. Off unless the variable is set.
///
/// This is the iOS half of the layout check that
/// internal/jsserve/fill_height_test.go runs in Chrome: same program
/// (parityfixture.FillSource), same pages, same rule
/// (parityfixture.FillCases). The boxes are SwiftUI's own, so the app has
/// to run: on iOS the layout is not a function the runtime computes, it is
/// what VStack, HStack and the frames around each view make of it.
///
/// A view is named by what it shows, the way a person reading the screen
/// would point at it: a text by its words, an image by its src, and a
/// container by its tag and the first of those inside it, or by its tag
/// alone when there is none. A navigationStack is "body": the box it is
/// given is the page body under the bar.
@MainActor
enum LayoutProbe {
    static let enabled = ProcessInfo.processInfo.environment["MAR_LAYOUT_PROBE"] != nil

    private static var boxes: [String: CGRect] = [:]

    static func record(_ name: String, _ box: CGRect) {
        boxes[name] = box
    }

    static func run(_ list: String) async {
        let ctx = AppContext.shared
        for path in list.split(separator: ",").map(String.init) {
            boxes = [:]
            // Nav.replace: a new root, built fresh.
            ctx.navigate(path: path, replace: true)
            // SwiftUI lays the new page out on the run loop; the boxes
            // arrive through onGeometryChange once it has.
            try? await Task.sleep(nanoseconds: 900_000_000)
            for (name, box) in boxes.sorted(by: { ($0.value.minY, $0.key) < ($1.value.minY, $1.key) }) {
                print("[mar] LAYOUT \(path) \(name) y=\(fmt(box.minY)) h=\(fmt(box.height)) w=\(fmt(box.width))")
            }
        }
        print("[mar] LAYOUT DONE")
    }

    private static func fmt(_ x: CGFloat) -> String { String(format: "%.1f", Double(x)) }

    /// What a view is called in the probe's report.
    static func name(_ view: MarView) -> String {
        switch view.tag {
        case "text", "title", "subtitle", "errorText":
            return view.text
        case "image":
            for a in view.attrs where a.name == "src" {
                if case .string(let s) = a.value { return s }
            }
            return "image"
        case "navigationStack":
            return "body"
        default:
            if let leaf = firstLeaf(view) { return view.tag + ":" + leaf }
            return view.tag
        }
    }

    private static func firstLeaf(_ view: MarView) -> String? {
        for child in view.children {
            switch child.tag {
            case "text", "title", "subtitle", "errorText", "image":
                return name(child)
            default:
                if let found = firstLeaf(child) { return found }
            }
        }
        return nil
    }
}

/// Reports the box of a page with no navigation bar as "body": the column
/// its view is laid out in, inside the page's margin.
struct LayoutProbeBody: ViewModifier {
    func body(content: Content) -> some View {
        if LayoutProbe.enabled {
            content.onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { box in
                LayoutProbe.record("body", box)
            }
        } else {
            content
        }
    }
}

/// Reports the box SwiftUI gave the view it wraps, in window coordinates.
struct LayoutProbeBox: ViewModifier {
    let view: MarView

    func body(content: Content) -> some View {
        if LayoutProbe.enabled {
            let name = LayoutProbe.name(view)
            content.onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { box in
                LayoutProbe.record(name, box)
            }
        } else {
            content
        }
    }
}
#endif

extension View {
    /// Marks the box a page with no navigation bar lays its view out in, for
    /// the layout probe (DEBUG); a release build draws it unchanged.
    func layoutProbeBody() -> some View {
        #if DEBUG
        modifier(LayoutProbeBody())
        #else
        self
        #endif
    }
}
