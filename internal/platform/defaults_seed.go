package platform

import (
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
)

//go:embed defaults/manifest.json defaults/agents/*.md defaults/skills/*/SKILL.md
var defaultAssets embed.FS

type defaultSkillItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	File string `json:"file"`
}

type defaultMCPItem struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Optional bool   `json:"optional"`
}

type defaultAgentItem struct {
	SubagentOnly   bool     `json:"subagent_only,omitempty"`
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	File           string   `json:"file"`
	Role           string   `json:"role"`
	SubagentIDs    []string `json:"subagent_ids"`
	MCPIDs         []string `json:"mcp_ids"`
	OptionalMCPIDs []string `json:"optional_mcp_ids"`
	SkillIDs       []string `json:"skill_ids"`
}

type defaultsManifest struct {
	Version int                `json:"version"`
	Skills  []defaultSkillItem `json:"skills"`
	MCP     []defaultMCPItem   `json:"mcp"`
	Agents  []defaultAgentItem `json:"agents"`
}

type defaultsMeta struct {
	ManifestVersion int               `json:"manifest_version"`
	KnownIDs        []string          `json:"known_ids"`
	SeededAt        string            `json:"seeded_at,omitempty"`
	Hashes          map[string]string `json:"hashes,omitempty"`
}

type SeedReport struct {
	Version      int      `json:"version"`
	JadxCLIReady bool     `json:"jadx_cli_ready"`
	Retired      []string `json:"retired,omitempty"`
	Seeded       []string `json:"seeded"`
	Upgraded     []string `json:"upgraded,omitempty"`
	Existing     []string `json:"existing"`
	Skipped      []string `json:"skipped"`
	Warnings     []string `json:"warnings,omitempty"`
}

type DefaultItemState struct {
	SubagentOnly bool   `json:"subagent_only,omitempty"`
	Kind         string `json:"kind"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	Role         string `json:"role,omitempty"`
	Optional     bool   `json:"optional,omitempty"`
	Installed    bool   `json:"installed"`
	Enabled      bool   `json:"enabled,omitempty"`
	Builtin      bool   `json:"builtin,omitempty"`
	Customized   bool   `json:"customized,omitempty"`
	Status       string `json:"status"`
	Note         string `json:"note,omitempty"`
}

type DefaultsStatus struct {
	ToolsDirectory          string             `json:"tools_directory,omitempty"`
	ToolsDirectoryAvailable bool               `json:"tools_directory_available"`
	ToolsDirectoryError     string             `json:"tools_directory_error,omitempty"`
	CustomToolPaths         []string           `json:"custom_tool_paths"`
	Version                 int                `json:"version"`
	SeededAt                string             `json:"seeded_at,omitempty"`
	JadxCLIReady            bool               `json:"jadx_cli_ready"`
	Toolchain               Toolchain          `json:"toolchain"`
	Items                   []DefaultItemState `json:"items"`
	Warnings                []string           `json:"warnings,omitempty"`
}

type DefaultsSyncResult struct {
	Report SeedReport     `json:"report"`
	Status DefaultsStatus `json:"status"`
}

func defaultAsset(file string) (string, error) {
	clean := path.Clean(file)
	if clean != file || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
		return "", fmt.Errorf("默认资源路径无效: %s", file)
	}
	b, e := defaultAssets.ReadFile("defaults/" + clean)
	if e != nil {
		return "", e
	}
	if len(b) == 0 || len(b) > 1<<20 {
		return "", fmt.Errorf("默认资源为空或超过 1 MiB: %s", file)
	}
	return string(b), nil
}

func loadDefaultManifest() (defaultsManifest, error) {
	var m defaultsManifest
	b, e := defaultAssets.ReadFile("defaults/manifest.json")
	if e != nil {
		return m, e
	}
	if e = json.Unmarshal(b, &m); e != nil {
		return m, fmt.Errorf("默认清单解析失败: %w", e)
	}
	if e = validateDefaultManifest(&m); e != nil {
		return m, e
	}
	return m, nil
}

func validateDefaultManifest(m *defaultsManifest) error {
	if m.Version < 1 {
		return fmt.Errorf("默认清单版本无效")
	}
	ids := map[string]bool{}
	mcpIDs := map[string]bool{}
	validate := func(kind, id, name, file string) (string, error) {
		key := kind + "/" + id
		if !runtimeID.MatchString(id) || strings.TrimSpace(name) == "" || len(name) > 160 || ids[key] {
			return "", fmt.Errorf("默认清单条目无效: %s", key)
		}
		ids[key] = true
		return defaultAsset(file)
	}
	for _, v := range m.Skills {
		if _, e := validate("skills", v.ID, v.Name, v.File); e != nil {
			return e
		}
	}
	for _, v := range m.MCP {
		if !runtimeID.MatchString(v.ID) || strings.TrimSpace(v.Name) == "" || mcpIDs[v.ID] || ids["mcp/"+v.ID] {
			return fmt.Errorf("默认 MCP 清单条目无效: %s", v.ID)
		}
		mcpIDs[v.ID] = true
		ids["mcp/"+v.ID] = true
	}
	for i := range m.Agents {
		v := &m.Agents[i]
		if _, e := validate("agents", v.ID, v.Name, v.File); e != nil {
			return e
		}
		if v.Role == "" {
			v.Role = "specialist"
		}
		if v.Role != "specialist" && v.Role != "orchestrator" {
			return fmt.Errorf("默认 Agent %s 的角色无效: %s", v.ID, v.Role)
		}
		if len(v.SubagentIDs)+len(v.MCPIDs)+len(v.OptionalMCPIDs)+len(v.SkillIDs) > 0 {
			return fmt.Errorf("默认 Agent %s 不再声明能力绑定，由 AI 自主选择", v.ID)
		}
	}

	return nil
}

func defaultItemHashV1(v RuntimeItem) string {
	payload, _ := json.Marshal([]any{v.ID, v.Name, v.Content, v.Transport, v.Command, v.Args, v.URL, v.MCPIDs, v.OptionalMCPIDs, v.SkillIDs, v.Optional, v.EnvironmentKeys})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func defaultItemHash(v RuntimeItem) string {
	payload, _ := json.Marshal([]any{v.ID, v.Name, v.Content, v.Transport, v.Command, v.Args, v.URL, v.MCPIDs, v.OptionalMCPIDs, v.SkillIDs, v.Optional, v.EnvironmentKeys, v.Role, v.SubagentIDs})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// v1 hashes predate role/subagent fields; unchanged v1 items must stay
// recognized as built-in rather than being reported as customized.
func defaultItemMatches(stored string, v RuntimeItem) bool {
	if stored == "" {
		return false
	}
	if stored == defaultItemHash(v) {
		return true
	}
	// v1 predates roles/subagents; only specialists can match the old payload.
	return agentRole(v) == "specialist" && len(v.SubagentIDs) == 0 && stored == defaultItemHashV1(v)
}

func defaultAgentRuntimeItem(v defaultAgentItem, content string) RuntimeItem {
	role := v.Role
	if role == "" {
		role = "specialist"
	}
	return RuntimeItem{ID: v.ID, Name: v.Name, Content: content, Role: role, SubagentOnly: v.SubagentOnly || v.ID == capabilityResearchAgentID || v.ID == guardAuditorAgentID}
}

// Explicit migrations only. Matching a stored hash proves that the shipped
// content/name/bindings were not customized; disabled and deleted items stay so.
func defaultUpgradeVersion(kind, id string) int {
	switch kind + "/" + id {
	case "agents/client-rce", "agents/api-authorization", "agents/dynamic-validator", "agents/evidence-review",
		"agents/mobile-reverse", "agents/sql-injection", "agents/sensitive-exposure",
		"skills/jsb-chain-probe", "skills/dynamic-validator", "skills/orchestrator-playbook",
		"skills/security-report-writing", "skills/sqli-validation", "skills/android-dynamic",
		"skills/im-zero-click", "skills/api-authz-validation", "skills/sensitive-exposure-review",
		"skills/evidence-and-cost", "skills/web-api-recon":
		return 19
	}
	switch kind + "/" + id {
	case "skills/jsb-chain-probe", "skills/runtime-investigation", "skills/dynamic-validator", "agents/dynamic-validator":
		return 18
	}
	switch kind + "/" + id {
	case "skills/android-reverse", "skills/dynamic-validator", "skills/security-report-writing", "agents/client-lead", "agents/mobile-reverse", "agents/dynamic-validator":
		return 17
	}
	switch kind + "/" + id {
	case "agents/dynamic-validator", "agents/client-lead", "agents/mobile-reverse", "agents/evidence-review",
		"skills/dynamic-validator", "skills/orchestrator-playbook", "skills/runtime-investigation",
		"skills/android-dynamic", "skills/evidence-and-cost", "skills/security-report-writing":
		return 16
	}
	switch kind + "/" + id {
	case "skills/android-reverse", "agents/mobile-reverse", "skills/security-report-writing":
		return 15
	}
	switch kind + "/" + id {
	case "skills/android-dynamic", "skills/evidence-and-cost", "skills/dynamic-validator":
		return 14
	}
	switch kind + "/" + id {
	case "agents/client-lead", "agents/mobile-reverse", "skills/android-reverse":
		return 13
	}

	switch kind + "/" + id {
	case "agents/client-lead", "agents/mobile-reverse", "agents/mobile-secrets", "skills/android-reverse":
		return 12
	}

	switch kind + "/" + id {
	case "agents/server-lead", "agents/client-lead", "agents/web-api-recon", "agents/evidence-review", "agents/server-feature-test", "agents/dynamic-validator", "skills/server-feature-test", "skills/web-api-recon", "skills/evidence-and-cost", "skills/dynamic-validator":
		return 11
	}

	if kind == "agents" && id == guardAuditorAgentID {
		return 8
	}
	switch kind + "/" + id {
	case "agents/client-lead", "agents/server-lead", "agents/mobile-reverse", "agents/web-api-recon", "agents/evidence-review",
		"skills/android-reverse", "skills/web-api-recon", "skills/orchestrator-playbook", "skills/evidence-and-cost":
		return 9
	}
	return 0
}

// EnsureRuntimeDefaults installs missing bundled items. Startup mode never
// resurrects an ID this store has already seen; repair mode reinstalls any
// manifest item that is currently absent. Explicit migrations update only
// untouched embedded templates; custom content, source trees and snapshots stay.
func EnsureRuntimeDefaults(s *Store, tc Toolchain, repair bool, progress ...func(string, string) error) (SeedReport, error) {
	m, e := loadDefaultManifest()
	report := SeedReport{Version: m.Version, JadxCLIReady: tc.JadxCLIReady(), Seeded: []string{}, Existing: []string{}, Skipped: []string{}, Warnings: []string{}}
	if e != nil {
		return report, e
	}
	e = s.transaction(func(tx *sql.Tx) error {
		meta, e := get[defaultsMeta](tx, "runtime_meta", "runtime_meta:defaults")
		if e != nil && e != errNotFound {
			return e
		}
		if meta.Hashes == nil {
			meta.Hashes = map[string]string{}
		}
		known := map[string]bool{}
		for _, key := range meta.KnownIDs {
			known[key] = true
		}
		changed := false
		installItem := func(kind, id string, build func() (RuntimeItem, error), hash string) error {
			key := kind + "/" + id
			if existing, e := get[RuntimeItem](tx, "runtime_"+kind, "runtime_"+kind+":"+id); e == nil {
				upgradeVersion := defaultUpgradeVersion(kind, id)
				if m.Version >= 21 && (kind == "agents" || kind == "skills") {
					upgradeVersion = m.Version
				}
				if upgradeVersion > 0 && existing.Builtin && existing.BuiltinVersion < upgradeVersion && existing.SourcePath == "" && defaultItemMatches(meta.Hashes[key], existing) {
					template, err := build()
					if err != nil {
						return err
					}
					item := existing
					item.Name, item.Content, item.Role = template.Name, template.Content, template.Role
					item.SubagentIDs, item.MCPIDs = template.SubagentIDs, template.MCPIDs
					item.OptionalMCPIDs, item.SkillIDs = template.OptionalMCPIDs, template.SkillIDs
					item.SubagentOnly = template.SubagentOnly
					item.BuiltinVersion = upgradeVersion
					item.UpdatedAt = now()
					if err := save(tx, "runtime_"+kind, "runtime_"+kind+":"+id, item); err != nil {
						return err
					}
					meta.Hashes[key] = hash
					report.Upgraded = append(report.Upgraded, key)
					changed = true
				}
				if !known[key] {
					known[key] = true
					changed = true
				}
				report.Existing = append(report.Existing, key)
				return nil
			} else if e != errNotFound {
				return e
			}
			if known[key] && !repair {
				report.Skipped = append(report.Skipped, key)
				return nil
			}
			item, e := build()
			if e != nil {
				return e
			}
			item.Builtin = true
			item.BuiltinVersion = m.Version
			item.Enabled = true
			item.UpdatedAt = now()
			if e = save(tx, "runtime_"+kind, "runtime_"+kind+":"+id, item); e != nil {
				return e
			}
			known[key] = true
			changed = true
			meta.Hashes[key] = hash
			report.Seeded = append(report.Seeded, key)
			return nil
		}
		install := func(kind, id string, build func() (RuntimeItem, error), hash string) error {
			if err := installItem(kind, id, build, hash); err != nil {
				return err
			}
			key, action := kind+"/"+id, "preserved"
			if slices.Contains(report.Seeded, key) {
				action = "installing"
			} else if slices.Contains(report.Upgraded, key) {
				action = "upgrading"
			}
			for _, notify := range progress {
				if err := notify(key, action); err != nil {
					return err
				}
			}
			return nil
		}

		for _, v := range m.Skills {
			content, e := defaultAsset(v.File)
			if e != nil {
				return e
			}
			item := RuntimeItem{ID: v.ID, Name: v.Name, Content: content}
			if e = install("skills", v.ID, func() (RuntimeItem, error) { return item, nil }, defaultItemHash(item)); e != nil {
				return e
			}
		}
		for _, v := range m.Agents {
			content, e := defaultAsset(v.File)
			if e != nil {
				return e
			}
			item := defaultAgentRuntimeItem(v, content)
			if e = install("agents", v.ID, func() (RuntimeItem, error) { return item, nil }, defaultItemHash(item)); e != nil {
				return e
			}
		}
		if changed || meta.ManifestVersion != m.Version {
			meta.ManifestVersion = m.Version
			meta.SeededAt = now()
			meta.KnownIDs = make([]string, 0, len(known))
			for key := range known {
				meta.KnownIDs = append(meta.KnownIDs, key)
			}
			sort.Strings(meta.KnownIDs)
			return save(tx, "runtime_meta", "runtime_meta:defaults", meta)
		}
		return nil
	})
	return report, e
}

func RuntimeDefaultsStatus(s *Store, tc Toolchain) (DefaultsStatus, error) {
	m, e := loadDefaultManifest()
	out := DefaultsStatus{Version: m.Version, Toolchain: tc, JadxCLIReady: tc.JadxCLIReady(), Items: []DefaultItemState{}, Warnings: []string{}}
	directory, directoryErr := s.toolsDirectory()
	out.ToolsDirectory, out.ToolsDirectoryAvailable = directory, directoryErr == nil
	if directoryErr != nil {
		out.ToolsDirectoryError = directoryErr.Error()
	}
	if paths, pathErr := s.ToolPathsSettings(); pathErr == nil {
		out.CustomToolPaths = paths.Directories
	} else {
		out.CustomToolPaths = []string{}
	}
	if e != nil {
		return out, e
	}
	e = s.transaction(func(tx *sql.Tx) error {
		meta, e := get[defaultsMeta](tx, "runtime_meta", "runtime_meta:defaults")
		if e != nil && e != errNotFound {
			return e
		}
		out.SeededAt = meta.SeededAt
		if meta.Hashes == nil {
			meta.Hashes = map[string]string{}
		}
		check := func(kind, id, name string, optional bool, template RuntimeItem) error {
			state := DefaultItemState{Kind: kind, ID: id, Name: name, Role: template.Role, Optional: optional, SubagentOnly: template.SubagentOnly}
			v, e := get[RuntimeItem](tx, "runtime_"+kind, "runtime_"+kind+":"+id)
			if e == errNotFound {
				state.Status = "missing"
			} else if e != nil {
				return e
			} else {
				state.Installed, state.Enabled, state.Builtin = true, v.Enabled, v.Builtin
				if kind == "agents" {
					state.Role = v.Role
					state.SubagentOnly = agentSubagentOnly(v)
				}
				if kind != "mcp" || template.Command != "" {
					if stored := meta.Hashes[kind+"/"+id]; stored != "" {
						state.Customized = !defaultItemMatches(stored, v)
					}
				}
				state.Status = "installed"
				if state.Customized {
					state.Status = "customized"
				}
			}

			out.Items = append(out.Items, state)
			return nil
		}
		for _, v := range m.Skills {
			content, e := defaultAsset(v.File)
			if e != nil {
				return e
			}
			if e = check("skills", v.ID, v.Name, false, RuntimeItem{ID: v.ID, Name: v.Name, Content: content}); e != nil {
				return e
			}
		}
		for _, v := range m.Agents {
			content, e := defaultAsset(v.File)
			if e != nil {
				return e
			}
			template := defaultAgentRuntimeItem(v, content)
			if e = check("agents", v.ID, v.Name, false, template); e != nil {
				return e
			}
		}
		return nil
	})
	if tc.JadxCLIPath() == "" {
		out.Warnings = append(out.Warnings, "未检测到 jadx CLI，可在「内置默认项」一键安装或添加本地工具目录")
	}
	if tc.JavaHome == "" {
		out.Warnings = append(out.Warnings, "未检测到有效 JDK，jadx CLI 暂不可用")
	}

	return out, e
}
