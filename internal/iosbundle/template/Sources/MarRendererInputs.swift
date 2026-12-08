// The text, picker and date inputs of the SwiftUI renderer (MarRenderer):
// UI.textField, UI.textArea, UI.picker and UI.datePicker, with the
// input-kind attrs they read. Mirror of the same inputs in runtime.js's
// createDOM.

import SwiftUI

// MARK: - Input kinds
//
// Mirrors the JS runtime's input-kind flag attrs so iOS Keychain,
// the keyboard, and AutoFill behave the same way password managers
// + form autofill do on the web. Each attr maps to a slot in
// `InputAttrs`; multiple attrs combine (e.g. `[numeric, oneTimeCode]`
// gets the numeric keyboard AND the iOS Mail OTP autofill).

private struct InputAttrs {
    var keyboardType: UIKeyboardType = .default
    var textContentType: UITextContentType?
    var isSecure: Bool = false
}

/// Reads every input-kind flag attr off the view and folds them
/// into a single InputAttrs. Composable: `inputKindNumeric` plus
/// `inputKindOneTimeCode` gives a numeric keypad with the iOS
/// "Code from Mail" autofill suggestion.
private func readInputAttrs(_ view: MarView) -> InputAttrs {
    var attrs = InputAttrs()
    for a in view.attrs {
        switch a.name {
        case "inputKindEmail":
            attrs.keyboardType = .emailAddress
            attrs.textContentType = .emailAddress
        case "inputKindPassword":
            attrs.isSecure = true
            attrs.textContentType = .password
        case "inputKindNewPassword":
            attrs.isSecure = true
            attrs.textContentType = .newPassword
        case "inputKindNumeric":
            attrs.keyboardType = .numberPad
        case "inputKindOneTimeCode":
            attrs.textContentType = .oneTimeCode
        case "inputKindNumericCode":
            // UI.numericCode bundles numeric keypad + Code-from-Mail
            // autofill: the OTP/2FA case in one attr.
            attrs.keyboardType = .numberPad
            attrs.textContentType = .oneTimeCode
        default: break
        }
    }
    return attrs
}

/// Returns the Msg attached as `submit` on the view, or nil if absent.
private func submitAttr(_ view: MarView) -> MarValue? {
    for attr in view.attrs where attr.name == "submit" {
        return attr.value
    }
    return nil
}

/// Mar's UI.textField: TextField with a placeholder argument and the
/// shared input-kind / submit logic.
struct MarUITextField: View {
    let view: MarView
    let dispatch: (MarValue) -> Void

    var body: some View {
        let attrs = readInputAttrs(view)
        Group {
            if attrs.isSecure {
                SecureField(placeholder, text: binding)
            } else {
                TextField(placeholder, text: binding)
            }
        }
        .textInputAutocapitalization(.never)
        .autocorrectionDisabled()
        .keyboardType(attrs.keyboardType)
        .textContentType(attrs.textContentType)
        .onSubmit {
            if let submitMsg = submitAttr(view) {
                dispatch(submitMsg)
            }
        }
        // Honor `disabled` on text fields too, not just buttons.
        // Without this, the JS side correctly locks the input
        // during a busy/loading service call but iOS keeps the
        // field editable: the operator can keep typing AFTER
        // pressing Send / Submit, and their post-submit keystrokes
        // silently land in the model AFTER the response resets
        // draft="": a confusing "where did my text go" moment.
        // Mirrors the .disabled() applied to the button case
        // upstream in the renderer.
        .disabled(isDisabled(view))
        // Apply width attr when present. The unit is always `chars`
        // (the type system rules out `width (lines N)` at compile
        // time), so we translate to an approximate point width:
        // N * average-character-width at the body font. 9pt per char
        // is a rough approximation for the system body font; it's
        // not pixel-perfect with the running font but close enough
        // that `chars 6` feels like 6 character columns.
        .frame(maxWidth: widthInPoints(view))
    }

    private var placeholder: String {
        for a in view.attrs where a.name == "placeholder" {
            if case .string(let s) = a.value { return s }
        }
        return ""
    }

    private var binding: Binding<String> {
        Binding(
            get: { view.text },
            set: { newValue in
                guard let onChange = view.msg else { return }
                if let msg = try? Eval.apply(onChange, .string(newValue)) {
                    dispatch(msg)
                }
            }
        )
    }
}

/// Mar's UI.textArea: multi-line TextEditor mirroring textField's
/// wiring (value binding, width / height sizing, disabled). TextEditor
/// has no placeholder, so we overlay one while the value is empty.
struct MarUITextArea: View {
    let view: MarView
    let dispatch: (MarValue) -> Void

    var body: some View {
        let lines = heightInLines(view) ?? 4
        ZStack(alignment: .topLeading) {
            if view.text.isEmpty {
                Text(placeholder)
                    .foregroundStyle(.secondary)
                    .padding(.top, 8)
                    .padding(.leading, 5)
                    .allowsHitTesting(false)
            }
            TextEditor(text: binding)
                .frame(minHeight: CGFloat(lines) * 22)
                .scrollContentBackground(.hidden)
        }
        .frame(maxWidth: widthInPoints(view))
        .disabled(isDisabled(view))
        .overlay(
            RoundedRectangle(cornerRadius: 8)
                .stroke(Color.secondary.opacity(0.3), lineWidth: 1)
        )
    }

    private var placeholder: String {
        for a in view.attrs where a.name == "placeholder" {
            if case .string(let s) = a.value { return s }
        }
        return ""
    }

    private var binding: Binding<String> {
        Binding(
            get: { view.text },
            set: { newValue in
                guard let onChange = view.msg else { return }
                if let msg = try? Eval.apply(onChange, .string(newValue)) {
                    dispatch(msg)
                }
            }
        )
    }
}

/// Mar's UI.picker: single-selection menu. The builtin stashes the
/// selected value, the option list, and the `(a -> String)` label fn
/// as attrs; the `(a -> msg)` onChange rides on `view.msg`. MarValue
/// isn't Hashable, so we tag options by index and match the current
/// selection by its rendered label (unique per option in a picker).
struct MarUIPicker: View {
    let view: MarView
    let dispatch: (MarValue) -> Void

    var body: some View {
        let options = pickerOptions(view)
        let labels = options.map { pickerLabel(view, $0) }
        let selected = labels.firstIndex(of: pickerLabel(view, attrValue(view, "selected") ?? .unit)) ?? 0
        Picker("", selection: Binding<Int>(
            get: { selected },
            set: { i in
                guard i >= 0, i < options.count, let onChange = view.msg else { return }
                if let msg = try? Eval.apply(onChange, options[i]) {
                    dispatch(msg)
                }
            }
        )) {
            ForEach(0..<labels.count, id: \.self) { i in
                Text(labels[i]).tag(i)
            }
        }
        .pickerStyle(.menu)
        .labelsHidden()
        .disabled(isDisabled(view))
        // `width (chars N)` caps the picker's width, as the web's
        // applySizing caps its select (MarUITextField's rule).
        .frame(maxWidth: widthInPoints(view))
    }
}

/// Mar's UI.datePicker: a date-only field. The builtin stashes the Date it
/// shows as the `value` attr; the `(Date -> msg)` onChange rides on
/// `view.msg`. The day crosses the picker as its label, so a pick hands back
/// the Date whose label was picked, the Date the web renderer hands back
/// (MarCivil.pickerDate / pickedDay).
struct MarUIDatePicker: View {
    let view: MarView
    let dispatch: (MarValue) -> Void

    private func current(_ tz: TimeZone) -> Date {
        // value is a concrete Date: datePicker is pure; the program owns
        // the value and seeds "today" via `Cmd.perform GotToday Date.today`.
        if case .date(let days)? = attrValue(view, "value") {
            return MarCivil.pickerDate(days, tz)
        }
        return MarCivil.pickerRange(tz).lowerBound
    }

    var body: some View {
        let tz = MarCivil.pickerZone()
        DatePicker("", selection: Binding<Date>(
            get: { current(tz) },
            set: { newDate in
                guard let onChange = view.msg, let days = MarCivil.pickedDay(newDate, tz),
                      let picked = try? MarCivil.dateOf("the picked day", days) else { return }
                if let msg = try? Eval.apply(onChange, picked) {
                    dispatch(msg)
                }
            }
        ), in: MarCivil.pickerRange(tz), displayedComponents: [.date])
        .environment(\.calendar, MarCivil.pickerCalendar(tz))
        .environment(\.timeZone, tz)
        .labelsHidden()
        .disabled(isDisabled(view))
        // `width (chars N)` caps the field's width, as the web's
        // applySizing caps its date input (MarUITextField's rule).
        .frame(maxWidth: widthInPoints(view))
    }
}

/// The option list packed onto a picker view by the builtin.
private func pickerOptions(_ view: MarView) -> [MarValue] {
    if case .list(let xs)? = attrValue(view, "options") { return xs }
    return []
}

/// Applies the picker's `toLabel` function to one option value,
/// returning the display string ("" if it isn't a function/string).
@MainActor
private func pickerLabel(_ view: MarView, _ value: MarValue) -> String {
    guard let fn = attrValue(view, "toLabel"),
          let r = try? Eval.apply(fn, value),
          case .string(let s) = r else { return "" }
    return s
}
