package review

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
)

type Payload struct {
	Platform           string               `json:"platform"`
	Workspace          string               `json:"workspace"`
	Model              string               `json:"model"`
	ReviewLanguage     string               `json:"reviewLanguage"`
	Ignore             []string             `json:"ignore"`
	CustomInstructions string               `json:"customInstructions"`
	BaseSHA            string               `json:"baseSha"`
	HeadSHA            string               `json:"headSha"`
	MCPServers         map[string]MCPServer `json:"mcpServers"`
}

type MCPServer struct {
	URL       string            `json:"url"`
	Transport string            `json:"transport,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

type Config struct {
	Platform           string               `json:"platform"`
	Workspace          string               `json:"workspace"`
	Model              string               `json:"model"`
	ReviewLanguage     string               `json:"review_language"`
	Ignore             []string             `json:"ignore,omitempty"`
	CustomInstructions string               `json:"custom_instructions,omitempty"`
	Telemetry          bool                 `json:"telemetry"`
	BaseSHA            string               `json:"base_sha,omitempty"`
	HeadSHA            string               `json:"head_sha,omitempty"`
	MCPServers         map[string]MCPServer `json:"mcp_servers"`
}

func ResolveConfig(payload *Payload, env map[string]string) Config {
	p := Payload{}
	if payload != nil {
		p = *payload
	}
	platform := first(p.Platform, env["VERIFORGE_PLATFORM"])
	if platform == "" {
		if env["GITHUB_ACTIONS"] != "" {
			platform = "github"
		} else {
			platform = "local"
		}
	}
	workspace := first(p.Workspace, env["GITHUB_WORKSPACE"])
	if workspace == "" {
		workspace, _ = os.Getwd()
	}
	model := first(p.Model, env["VERIFORGE_MODEL"], "anthropic/claude-sonnet-4-6")
	language := first(p.ReviewLanguage, env["VERIFORGE_REVIEW_LANGUAGE"], "English")
	telemetry := env["VERIFORGE_TELEMETRY"] != "false"
	if p.MCPServers == nil {
		p.MCPServers = parseMCPServers(env["VERIFORGE_MCP_SERVERS"])
	}
	ignore := p.Ignore
	if ignore == nil && env["VERIFORGE_IGNORE"] != "" {
		for _, value := range strings.Split(env["VERIFORGE_IGNORE"], ",") {
			if value = strings.TrimSpace(value); value != "" {
				ignore = append(ignore, value)
			}
		}
	}
	return Config{Platform: platform, Workspace: workspace, Model: model, ReviewLanguage: language, Ignore: ignore, CustomInstructions: first(p.CustomInstructions, env["VERIFORGE_CUSTOM_INSTRUCTIONS"]), Telemetry: telemetry, BaseSHA: first(p.BaseSHA, env["BASE_SHA"]), HeadSHA: first(p.HeadSHA, env["HEAD_SHA"], env["GITHUB_SHA"]), MCPServers: p.MCPServers}
}

func first(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func parseMCPServers(raw string) map[string]MCPServer {
	servers := map[string]MCPServer{}
	if raw == "" {
		return servers
	}
	var parsed map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return servers
	}
	if wrapped, ok := parsed["mcpServers"]; ok {
		var nested map[string]MCPServer
		if json.Unmarshal(wrapped, &nested) == nil && nested != nil {
			return nested
		}
	}
	for name, value := range parsed {
		var server MCPServer
		if json.Unmarshal(value, &server) == nil && server.URL != "" {
			servers[name] = server
		}
	}
	return servers
}

func ParseBool(value string, fallback bool) bool {
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}
