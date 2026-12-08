import SwiftUI
import UIKit
internal import Vision
import VisionKit

/// Shown until the iPhone is paired with a Mac, and as a sheet to pair
/// another.
struct PairingView: View {
    /// Whether this is the sheet, over a Mac that's already paired.
    var adding = false

    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    @State private var scanning = false
    @State private var picked: PairTarget?

    var body: some View {
        NavigationStack {
            List {
                Section {
                    VStack(alignment: .leading, spacing: 10) {
                        Text(">_")
                            .font(.title2.monospaced().weight(.bold))
                            .foregroundStyle(Theme.accent)
                            .frame(width: 52, height: 52)
                            .background(Theme.accent.opacity(0.12), in: RoundedRectangle(cornerRadius: 12, style: .continuous))
                            .overlay(RoundedRectangle(cornerRadius: 12, style: .continuous).strokeBorder(Theme.accent.opacity(0.35), lineWidth: 1))
                            .accessibilityHidden(true)
                        Text(adding ? "Connect another Mac" : "Connect to your Mac")
                            .font(.title2.bold())
                            .foregroundStyle(Theme.text)
                        Text("On your Mac, run this in a terminal, then scan the code it shows.")
                            .foregroundStyle(Theme.muted)
                        HStack(spacing: 8) {
                            Text("$").foregroundStyle(Theme.dim)
                            Text("sbx-projects api --pair").foregroundStyle(Theme.text)
                        }
                        .font(.callout.monospaced())
                        .padding(.horizontal, 12)
                        .padding(.vertical, 8)
                        .background(Theme.bg, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                        .overlay(RoundedRectangle(cornerRadius: 8, style: .continuous).strokeBorder(Theme.line, lineWidth: 1))
                        .textSelection(.enabled)
                    }
                    .padding(.vertical, 8)
                }
                .listRowBackground(Theme.panel)

                Section {
                    Button { scanning = true } label: {
                        Label("Scan pairing code", systemImage: "qrcode.viewfinder")
                    }
                    Button { picked = .typed } label: {
                        Label("Enter an address", systemImage: "keyboard")
                    }
                } footer: {
                    Text("Not on the Mac's network? Enter its Tailscale address or MagicDNS name.")
                }
                .listRowBackground(Theme.panel)

                Section {
                    if app.browser.found.isEmpty {
                        HStack(spacing: 10) {
                            ProgressView()
                            Text("Looking for Macs running sbx-projects api").foregroundStyle(Theme.muted)
                        }
                    }
                    ForEach(app.browser.found) { mac in
                        Button { picked = .found(mac) } label: {
                            HStack {
                                Label(mac.name, systemImage: "laptopcomputer")
                                Spacer()
                                Image(systemName: "chevron.right").font(.footnote.weight(.semibold)).foregroundStyle(Theme.dim)
                            }
                        }
                        .tint(.primary)
                    }
                } header: {
                    Text("On this network")
                        .font(.system(size: 11.5, weight: .medium, design: .monospaced))
                        .tracking(0.7)
                } footer: {
                    if let error = app.browser.error {
                        Text("\(error) Check that Local Network access is on for sbx-projects in Settings.")
                    } else {
                        Text("Pick a Mac to type its code instead of scanning.")
                    }
                }
                .listRowBackground(Theme.panel)
            }
            .themedList()
            .navigationTitle(adding ? "Pair Another Mac" : "sbx-projects")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                if adding {
                    ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } }
                }
            }
            // Pairing switches the app to that Mac. Pairing again with the
            // Mac already shown leaves app.server as it was.
            .onChange(of: app.pairing) { _, pairing in
                if adding && !pairing && app.pairingError == nil { dismiss() }
            }
            .onAppear { app.browser.start() }
            .onDisappear { app.browser.stop() }
            .sheet(isPresented: $scanning) {
                ScanSheet { link in
                    scanning = false
                    Task { await app.pair(link: link) }
                }
            }
            .sheet(item: $picked) { EnterCodeView(target: $0) }
            .overlay {
                if app.pairing {
                    ProgressView("Pairing")
                        .padding(24)
                        .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 16))
                }
            }
            .alert("Couldn't pair", isPresented: Binding(get: { app.pairingError != nil && picked == nil }, set: { if !$0 { app.pairingError = nil } })) {
                Button("OK", role: .cancel) {}
            } message: {
                Text(app.pairingError ?? "")
            }
        }
    }
}

/// A Mac to pair with by typing its code: one found on the network, or
/// one at an address the person types.
enum PairTarget: Identifiable, Hashable {
    case found(MacBrowser.Found)
    case typed

    var id: String {
        switch self {
        case .found(let mac): "found:\(mac.id)"
        case .typed: "typed"
        }
    }
}

/// Pairing without the QR code. There is no fingerprint to pin in advance,
/// so the person compares the one the Mac sent with the one its terminal
/// shows.
private struct EnterCodeView: View {
    let target: PairTarget

    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    @State private var typed = ""
    @State private var connecting = false
    @State private var name: String?
    @State private var address: ServerAddress?
    @State private var others: [ServerAddress] = []
    @State private var fingerprint: String?
    @State private var error: String?
    @State private var code = ""
    @FocusState private var focus: Field?

    private enum Field { case address, code }

    private var cleanCode: String {
        code.uppercased().filter { $0.isLetter || $0.isNumber }
    }

    private var isTyped: Bool { target == .typed }

    /// Whether what's typed so far can't be connected to, such as an
    /// unclosed bracket.
    private var typedIsInvalid: Bool {
        !typed.trimmingCharacters(in: .whitespaces).isEmpty && ServerAddress(parsing: typed) == nil
    }

    private var displayName: String {
        if let name { return name }
        switch target {
        case .found(let mac): return mac.name
        case .typed: return ServerAddress(parsing: typed)?.host ?? "the Mac"
        }
    }

    var body: some View {
        NavigationStack {
            Form {
                Group {
                    if let fingerprint, address != nil {
                        Section {
                            Text(formatFingerprint(fingerprint))
                                .font(.callout.monospaced())
                                .textSelection(.enabled)
                        } header: {
                            Text("Certificate")
                        } footer: {
                            Text("This should match the Certificate line in the terminal on \(displayName). If it doesn't, something else is answering; don't pair.")
                        }
                        Section {
                            TextField("XXXX-XXXX", text: $code)
                                .font(.title3.monospaced())
                                .textInputAutocapitalization(.characters)
                                .autocorrectionDisabled()
                                .focused($focus, equals: .code)
                                .onSubmit(pair)
                        } header: {
                            Text("Pairing code")
                        } footer: {
                            Text("Shown under the QR code. It works once, for 5 minutes.")
                        }
                        if let e = app.pairingError {
                            Section { Text(e).foregroundStyle(Theme.fail) }
                        }
                    } else if isTyped && !connecting {
                        Section {
                            TextField("mac.tailnet.ts.net", text: $typed)
                                .font(.body.monospaced())
                                .keyboardType(.URL)
                                .textInputAutocapitalization(.never)
                                .autocorrectionDisabled()
                                .focused($focus, equals: .address)
                                .onSubmit(connectTyped)
                        } header: {
                            Text("Address")
                        } footer: {
                            if typedIsInvalid {
                                Text("That isn't an address the app can connect to. Type a host name or IP, such as my-mac.tail1234.ts.net or 100.101.102.103, with :port after it if needed, and brackets around an IPv6 address that has a port.")
                                    .foregroundStyle(Theme.fail)
                            } else {
                                Text("The Mac's IP address or host name, such as its Tailscale address or MagicDNS name. Add :port if sbx-projects api isn't on port \(String(ServerAddress.defaultPort)).")
                            }
                        }
                        if let error {
                            Section { Text(error).foregroundStyle(Theme.fail) }
                        }
                    } else if let error {
                        Section { Text(error).foregroundStyle(Theme.fail) }
                    } else {
                        Section { HStack { ProgressView(); Text("Connecting to \(displayName)").foregroundStyle(Theme.muted) } }
                    }
                }
                .listRowBackground(Theme.panel)
            }
            .themedList()
            .navigationTitle(isTyped && address == nil ? "Enter an Address" : displayName)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } }
                ToolbarItem(placement: .confirmationAction) {
                    if app.pairing || connecting {
                        ProgressView()
                    } else if isTyped && fingerprint == nil {
                        Button("Connect", action: connectTyped).disabled(ServerAddress(parsing: typed) == nil)
                    } else {
                        Button("Pair", action: pair).disabled(cleanCode.count != 8 || fingerprint == nil)
                    }
                }
            }
            .task {
                switch target {
                case .found(let mac):
                    do {
                        let a = try await MacBrowser.resolve(mac.endpoint)
                        await connect(to: a)
                    } catch {
                        self.error = "Couldn't connect to \(displayName): \(error.localizedDescription)"
                    }
                case .typed:
                    focus = .address
                }
            }
            .onChange(of: app.server) { _, server in
                if server != nil { dismiss() }
            }
        }
    }

    private func connectTyped() {
        guard let a = ServerAddress(parsing: typed), !connecting else { return }
        connecting = true
        Task {
            await connect(to: a)
            connecting = false
            if fingerprint == nil { focus = .address }
        }
    }

    private func connect(to a: ServerAddress) async {
        app.pairingError = nil
        error = nil
        do {
            let c = APIClient(address: a, fingerprint: nil, token: nil)
            let info = try await c.serverInfo(timeout: 8)
            guard let fp = c.seenFingerprint, fp.hasPrefix(info.id) else {
                error = "\(displayName) didn't present the certificate it advertises."
                return
            }
            name = info.name
            if !info.pairing {
                error = "Pairing isn't open on \(info.name). Run sbx-projects api --pair there, then try again."
                return
            }
            address = a
            others = info.addresses(port: a.port)
            fingerprint = fp
            focus = .code
        } catch {
            self.error = "Couldn't connect to \(displayName): \(error.localizedDescription)"
        }
    }

    private func pair() {
        guard let address, let fingerprint, cleanCode.count == 8 else { return }
        Task { await app.pair(address: address, fingerprint: fingerprint, code: cleanCode, others: others, typed: isTyped) }
    }
}

/// The camera, looking for an sbxp:// QR code.
private struct ScanSheet: View {
    let onLink: (String) -> Void
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            Group {
                if DataScannerViewController.isSupported && DataScannerViewController.isAvailable {
                    QRScanner(onLink: onLink).ignoresSafeArea()
                } else {
                    ContentUnavailableView("Scanning isn't available", systemImage: "camera",
                                           description: Text("Allow camera access for sbx-projects in Settings, or scan the code with the Camera app. It opens sbx-projects."))
                }
            }
            .navigationTitle("Scan pairing code")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } } }
        }
    }
}

private struct QRScanner: UIViewControllerRepresentable {
    let onLink: (String) -> Void

    func makeUIViewController(context: Context) -> DataScannerViewController {
        let vc = DataScannerViewController(
            recognizedDataTypes: [.barcode(symbologies: [.qr])],
            qualityLevel: .balanced,
            recognizesMultipleItems: false,
            isHighFrameRateTrackingEnabled: false,
            isHighlightingEnabled: true)
        vc.delegate = context.coordinator
        return vc
    }

    func updateUIViewController(_ vc: DataScannerViewController, context: Context) {
        if !vc.isScanning {
            try? vc.startScanning()
        }
    }

    static func dismantleUIViewController(_ vc: DataScannerViewController, coordinator: Coordinator) {
        vc.stopScanning()
    }

    func makeCoordinator() -> Coordinator { Coordinator(onLink: onLink) }

    final class Coordinator: NSObject, DataScannerViewControllerDelegate {
        let onLink: (String) -> Void
        private var done = false

        init(onLink: @escaping (String) -> Void) {
            self.onLink = onLink
        }

        func dataScanner(_ dataScanner: DataScannerViewController, didAdd addedItems: [RecognizedItem], allItems: [RecognizedItem]) {
            guard !done else { return }
            for item in addedItems {
                if case .barcode(let code) = item, let s = code.payloadStringValue, s.hasPrefix("sbxp://") {
                    done = true
                    dataScanner.stopScanning()
                    onLink(s)
                    return
                }
            }
        }
    }
}
