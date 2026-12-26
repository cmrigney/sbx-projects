#if DEBUG
import Foundation

/// What the previews show.
enum Samples {
    static let chat = decodeChat(status: "waiting", items: """
        {"id":1,"kind":"user","text":"What needs me right now?"},
        {"id":2,"kind":"tool","title":"Listed your sandboxes","status":"done"},
        {"id":3,"kind":"text","text":"**tide-clock** is asking which API to use:\\n\\n- `NOAA`, free\\n- `WorldTides`, paid"},
        {"id":4,"kind":"user","text":"NOAA. Then remove the old one"},
        {"id":5,"kind":"ask","text":"Remove claude-tide-old? Its unpushed work is lost.","options":[{"id":"yes","label":"Remove"},{"id":"no","label":"Cancel"}]}
        """)

    static let working = decodeChat(status: "working", items: """
        {"id":1,"kind":"user","text":"Start a sandbox on tide-clock to fix the timezone bug"},
        {"id":2,"kind":"tool","title":"Looked at your projects","status":"done"},
        {"id":3,"kind":"tool","title":"Starting a sandbox on tide-clock","status":"running"}
        """)

    static let empty = decodeChat(status: "idle", items: "")

    private static func decodeChat(status: String, items: String) -> Chat {
        let json = #"{"type":"snapshot","state":{"chat":1,"status":"\#(status)","model":"","limit":6},"items":[\#(items)]}"#
        return Chat.applying(try! JSONDecoder().decode(ChatEvent.self, from: Data(json.utf8)), to: nil)
    }

    static let projects: [Project] = try! JSONDecoder().decode([Project].self, from: Data("""
        [{"id":1,"name":"tide-clock","path":"/src/tide-clock","defaultBranch":"main","layout":"","kits":[]}]
        """.utf8))

    static let sandboxes: [Sandbox] = [
        sandbox("claude-tide-api", "Pick a tide API", "needsYou", "Asking a question"),
        sandbox("claude-tide-tz", "Fix the timezone bug", "working", "Running tests"),
        sandbox("codex-tide-docs", "Write the README", "ready", "Finished 4m ago"),
    ]

    private static func sandbox(_ name: String, _ title: String, _ state: String, _ status: String) -> Sandbox {
        let json = """
            {"name":"\(name)","projectId":1,"title":"\(title)","agent":"claude","agentLabel":"Claude Code","clone":true,"source":"branch",
             "running":true,"agentUp":true,"state":"\(state)","statusText":"\(status)","busy":false,"unread":false,"hasReply":true,
             "reportsActivity":true,"canPR":false,"canCheckout":false,"added":0,"removed":0,"files":0,"ports":[],"kits":[],"mcps":[],"createdAt":1}
            """
        return try! APIClient.decoder().decode(Sandbox.self, from: Data(json.utf8))
    }

    static let screen: [[ScreenRun]] = try! JSONDecoder().decode([[ScreenRun]].self, from: Data("""
        [[{"x":0,"t":"⏺","f":"2"},{"x":2,"t":"Update(clock.go)","bold":true}],
         [{"x":2,"t":"⎿ Added 2 lines"}],
         [{"x":4,"t":"+ loc := tz.Local()","f":"e4efec","b":"1f4a33"}],
         [],
         [{"x":0,"t":"⏺","f":"6"},{"x":2,"t":"All 14 tests pass."}],
         [],
         [{"x":0,"t":"Commit this?"},{"x":13,"t":" Yes ","reverse":true},{"x":19,"t":"No","faint":true}],
         [],
         [{"x":0,"t":"──────────────────────────────","f":"8"}],
         [{"x":0,"t":">"}]]
        """.utf8))
}

extension WatchModel {
    static var unsentSample: WatchModel {
        let m = WatchModel(phase: .live, chat: Samples.working, unsent: "Also bump the version")
        m.problem = "It may have arrived. Check the chat before sending it again."
        return m
    }
}
#endif
