package main

import (
	"bytes"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tomkp/freeagent-mcp/internal/config"
	"github.com/tomkp/freeagent-mcp/internal/tools"
)

type object = map[string]any

const (
	repo = "https://github.com/tomkp/freeagent-mcp"
	// redirectURI is the default FREEAGENT_REDIRECT_URI, which the user's FreeAgent app must list.
	redirectURI = "http://localhost:8976/callback"
)

// settings are the bundle's settings in the order they are written. A map would be
// written in alphabetical order, which is the order Claude Desktop then shows them in:
// "Allow deleting" above "Allow changes", and the two required fields in the middle.
type settings []struct {
	name  string
	value object
}

func (s settings) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range s {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(f.name)
		value, err := json.Marshal(f.value)
		if err != nil {
			return nil, err
		}
		b.Write(name)
		b.WriteByte(':')
		b.Write(value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// manifest is the manifest.json of the MCP Bundle (.mcpb) that Claude Desktop installs:
// https://github.com/modelcontextprotocol/mcpb/blob/main/MANIFEST.md. It is generated so
// the version and the list of tools can't drift from the code. The bundle holds a
// universal macOS binary and a Windows one in server/ (see `make bundle`).
//
// Settings the user leaves empty reach the server as the literal ${user_config.name},
// which config.Load treats as unset.
func manifest(version string, all []*mcp.Tool, registered map[string]tools.Info) []byte {
	var listed []object
	for _, t := range all {
		// Opt-in toolsets aren't on unless the user names them, so they aren't advertised.
		if !config.OptInToolsets[registered[t.Name].Toolset] {
			listed = append(listed, object{"name": t.Name, "description": t.Title})
		}
	}
	m := object{
		"manifest_version": "0.3",
		"name":             "freeagent-mcp",
		"display_name":     "FreeAgent",
		"version":          version,
		"description":      "Ask about your FreeAgent books: invoices, bills, expenses, bank transactions, projects, time and accounting reports.",
		"long_description": "Ask about your business in plain English. The server reads your FreeAgent account through FreeAgent's official API, and can only look unless you switch on changes below. With changes on, each one is shown to you first where the client can ask, and nothing is sent unless you accept it.\n\n" +
			"FreeAgent has no shared sign-in for tools like this, so you create your own app: sign in at https://dev.freeagent.com, create an app, add " + redirectURI + " to its OAuth redirect URIs, and paste its OAuth identifier and OAuth secret here. Then ask Claude to log in to FreeAgent: it gives you a link, you click Approve, and the login is kept on this computer.\n\n" +
			"An independent community project, not affiliated with or endorsed by FreeAgent.",
		"author":        object{"name": "tomkp", "url": "https://github.com/tomkp"},
		"repository":    object{"type": "git", "url": repo},
		"homepage":      repo,
		"documentation": repo + "#readme",
		"support":       repo + "/issues",
		"license":       "MIT",
		"icon":          "icon.png",
		"keywords":      []string{"freeagent", "accounting", "bookkeeping", "invoices", "expenses", "vat", "uk"},
		"server": object{
			"type":        "binary",
			"entry_point": "server/freeagent-mcp",
			"mcp_config": object{
				"command": "${__dirname}/server/freeagent-mcp",
				"args":    []string{},
				"env": object{
					"FREEAGENT_CLIENT_ID":     "${user_config.client_id}",
					"FREEAGENT_CLIENT_SECRET": "${user_config.client_secret}",
					"FREEAGENT_SANDBOX":       "${user_config.sandbox}",
					"FREEAGENT_ALLOW_WRITES":  "${user_config.allow_writes}",
					"FREEAGENT_ALLOW_DELETES": "${user_config.allow_deletes}",
					"FREEAGENT_ALLOW_EMAIL":   "${user_config.allow_email}",
					"FREEAGENT_TOOLSETS":      "${user_config.toolsets}",
					"FREEAGENT_FILES_DIR":     "${user_config.files_dir}",
				},
				"platform_overrides": object{
					"win32": object{"command": "${__dirname}/server/freeagent-mcp.exe"},
				},
			},
		},
		"compatibility": object{"platforms": []string{"darwin", "win32"}},
		// In the order Claude Desktop should show them: what it needs first, then the switches.
		"user_config": settings{
			{"client_id", object{
				"type":        "string",
				"title":       "OAuth identifier",
				"description": "From your app at https://dev.freeagent.com. The app's OAuth redirect URIs must include " + redirectURI,
				"required":    true,
			}},
			{"client_secret", object{
				"type":        "string",
				"title":       "OAuth secret",
				"description": "The same app's OAuth secret.",
				"sensitive":   true,
				"required":    true,
			}},
			{"sandbox", object{
				"type":        "boolean",
				"title":       "Use the FreeAgent sandbox",
				"description": "Connect to a sandbox company instead of your real books. The app must have been created for the sandbox.",
				"default":     false,
				"required":    false,
			}},
			{"allow_writes", object{
				"type":        "boolean",
				"title":       "Allow changes",
				"description": "Let the assistant create and update records: contacts, invoices, bills, expenses, bank transaction explanations, timeslips. Off, it can only read.",
				"default":     false,
				"required":    false,
			}},
			{"allow_deletes", object{
				"type":        "boolean",
				"title":       "Allow deleting",
				"description": "Also let it delete records. Needs Allow changes.",
				"default":     false,
				"required":    false,
			}},
			{"allow_email", object{
				"type":        "boolean",
				"title":       "Allow emailing customers",
				"description": "Also let it email invoices, estimates and credit notes to your customers. Needs Allow changes.",
				"default":     false,
				"required":    false,
			}},
			{"toolsets", object{
				"type":        "string",
				"title":       "Toolsets",
				"description": "Which groups of tools to offer, separated by commas: account, reference, contacts, invoices, estimates, bills, expenses, banking, projects, accounting. Leave empty for all of them.",
				"required":    false,
			}},
			{"files_dir", object{
				"type":        "directory",
				"title":       "Folder for receipts and downloads",
				"description": "The one folder the server may read attachments from and save downloads to. Leave empty and it touches no files.",
				"required":    false,
			}},
		},
		"tools": listed,
		// Which tools are offered depends on the switches above.
		"tools_generated":   true,
		"prompts_generated": true,
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(b, '\n')
}

// registryDescription is what the MCP Registry lists the server as. It allows 100 characters.
const registryDescription = "FreeAgent accounting: invoices, bills, expenses, banking and reports. Read-only unless you allow it"

// serverJSON is the server.json published to the MCP Registry
// (https://registry.modelcontextprotocol.io), which is where clients and directories
// look servers up. It points at a release's MCP Bundle; sha256 is that file's checksum,
// which clients check before installing it.
func serverJSON(version, sha256 string) []byte {
	m := object{
		"$schema":     "https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json",
		"name":        "io.github.tomkp/freeagent-mcp",
		"title":       "FreeAgent",
		"description": registryDescription,
		"version":     version,
		"repository":  object{"url": repo, "source": "github"},
		"icons": []object{{
			"src":      "https://raw.githubusercontent.com/tomkp/freeagent-mcp/main/packaging/icon.png",
			"mimeType": "image/png",
			"sizes":    []string{"512x512"},
		}},
		"packages": []object{{
			"registryType": "mcpb",
			"identifier":   repo + "/releases/download/v" + version + "/freeagent-mcp.mcpb",
			"fileSha256":   sha256,
			"transport":    object{"type": "stdio"},
			"environmentVariables": []object{
				{
					"name":        "FREEAGENT_CLIENT_ID",
					"description": "The OAuth identifier of your app at https://dev.freeagent.com, whose redirect URIs must include " + redirectURI,
					"isRequired":  true,
				},
				{
					"name":        "FREEAGENT_CLIENT_SECRET",
					"description": "The same app's OAuth secret",
					"isRequired":  true,
					"isSecret":    true,
				},
				{
					"name":        "FREEAGENT_SANDBOX",
					"description": "true to use the FreeAgent sandbox instead of your real books",
					"format":      "boolean",
				},
				{
					"name":        "FREEAGENT_ALLOW_WRITES",
					"description": "true to let the assistant create and update records. The default is read-only.",
					"format":      "boolean",
				},
				{
					"name":        "FREEAGENT_ALLOW_DELETES",
					"description": "true to also let it delete records. Needs FREEAGENT_ALLOW_WRITES.",
					"format":      "boolean",
				},
				{
					"name":        "FREEAGENT_ALLOW_EMAIL",
					"description": "true to also let it email customers. Needs FREEAGENT_ALLOW_WRITES.",
					"format":      "boolean",
				},
				{
					"name":        "FREEAGENT_TOOLSETS",
					"description": "Toolsets to offer, separated by commas: account, reference, contacts, invoices, estimates, bills, expenses, banking, projects, accounting, raw. The default is all but raw.",
				},
				{
					"name":        "FREEAGENT_FILES_DIR",
					"description": "The one folder the server may read attachments from and save downloads to. Unset, it touches no files.",
					"format":      "filepath",
				},
			},
		}},
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(b, '\n')
}
