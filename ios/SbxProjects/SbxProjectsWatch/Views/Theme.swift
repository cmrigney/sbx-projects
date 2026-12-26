import SwiftUI

/// The iPhone app's dark colours. A watch has no light mode, and its
/// background is black to meet the edge of the screen.
enum Theme {
    static let panel = Color(hex: 0x101E2B)
    static let line = Color(hex: 0x213749)
    static let text = Color(hex: 0xE4EFEC)
    static let muted = Color(hex: 0x93A9B5)
    static let dim = Color(hex: 0x7C93A2)
    static let accent = Color(hex: 0x85E8CD)
    /// Text on accent.
    static let accentInk = Color(hex: 0x101E2B)

    static let needs = Color(hex: 0xF5B94A)
    static let fail = Color(hex: 0xFF7B6E)
    static let work = Color(hex: 0x7CC4FF)
    static let ready = Color(hex: 0x85E8CD)
    static let parked = Color(hex: 0x6F8797)

    static let radius: CGFloat = 10

    /// The terminal's 16 colours, as the iPhone's has them.
    static let palette = [
        0x101E2B, 0xFF7B6E, 0x6FDC9A, 0xF5B94A, 0x7CC4FF, 0xD3A6FF, 0x85E8CD, 0xE4EFEC,
        0x5F7787, 0xFF9D93, 0x94E8B5, 0xFFD07A, 0xA5D6FF, 0xE2C2FF, 0xB0F2DF, 0xFFFFFF,
    ].map { Color(hex: $0) }
}

extension Color {
    init(hex: UInt32) {
        self.init(red: Double((hex >> 16) & 0xFF) / 255, green: Double((hex >> 8) & 0xFF) / 255, blue: Double(hex & 0xFF) / 255)
    }
}

extension StatusGroup {
    var color: Color {
        switch self {
        case .needsYou: Theme.needs
        case .working: Theme.work
        case .ready: Theme.ready
        case .parked: Theme.parked
        }
    }
}

extension SandboxState {
    var color: Color { self == .failed ? Theme.fail : group.color }

    private var group: StatusGroup { StatusGroup(self) }

    var symbol: String {
        switch self {
        case .needsYou: "questionmark"
        case .ready: "checkmark"
        case .failed: "xmark"
        case .working, .starting: "ellipsis"
        case .idle: "circle.fill"
        case .stopped: "pause.fill"
        }
    }
}

/// The one thing a screen is for, in mint; or not, on a panel.
struct PanelButtonStyle: ButtonStyle {
    var primary = false
    @Environment(\.isEnabled) private var isEnabled

    func makeBody(configuration: Configuration) -> some View {
        let shape = RoundedRectangle(cornerRadius: Theme.radius, style: .continuous)
        configuration.label
            .font(.body.weight(.semibold))
            .foregroundStyle(primary ? Theme.accentInk : Theme.text)
            .padding(.horizontal, 10)
            .frame(maxWidth: .infinity, minHeight: 40)
            .background(primary ? Theme.accent : Theme.panel, in: shape)
            .overlay(shape.strokeBorder(primary ? .clear : Theme.line, lineWidth: 1))
            .opacity(isEnabled ? (configuration.isPressed ? 0.7 : 1) : 0.4)
    }
}
