package auth

import "strings"

// ClientFamily is for telemetry only. Never trust a reported client for authorization
// or use its unbounded name, version, or user agent as a metric dimension.
func ClientFamily(name string) string {
	if len(name) > 256 {
		return ""
	}
	name = strings.ReplaceAll(strings.ToLower(name), "vs code", "vscode")
	for _, part := range strings.FieldsFunc(name, func(r rune) bool {
		return r < 'a' || r > 'z'
	}) {
		switch part {
		case "claude", "claudecode", "claudedesktop", "claudeai":
			return "Claude"
		case "copilot", "githubcopilot", "githubcopilotchat", "copilotcli":
			return "Copilot"
		case "cursor":
			return "Cursor"
		case "chatgpt":
			return "ChatGPT"
		case "codex":
			return "Codex"
		case "gemini":
			return "Gemini"
		case "vscode":
			return "VS Code"
		}
	}
	return ""
}
