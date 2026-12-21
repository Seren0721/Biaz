package platform

import (
	"baiz/internal/host"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// collectSwapEntries enumerates every managed file/directory in the extracted
// release package while strictly skipping user data directories (work/) and
// the update workspace (.baiz-update/). The web/ directory is expanded to its
// children so unrelated local files inside web/ remain untouched.
func collectSwapEntries(extractedDir string) ([]string, error) {
	items, err := os.ReadDir(extractedDir)
	if err != nil {
		return nil, err
	}
	var entries []string
	for _, item := range items {
		name := item.Name()
		lower := strings.ToLower(name)
		if lower == "work" || lower == updateDirName {
			continue
		}
		if lower == "web" && item.IsDir() {
			subItems, subErr := os.ReadDir(filepath.Join(extractedDir, name))
			if subErr != nil {
				return nil, subErr
			}
			for _, sub := range subItems {
				entries = append(entries, filepath.Join(name, sub.Name()))
			}
			continue
		}
		entries = append(entries, name)
	}
	sort.Strings(entries)
	return entries, nil
}

func (u *Updater) applyAndRelaunch(extractedDir string, entries []string, backupDir string) error {
	if runtime.GOOS == "windows" {
		return u.applyWindowsDeferred(extractedDir, entries, backupDir)
	}
	return u.applyUnixImmediate(extractedDir, entries, backupDir)
}

func stripMacQuarantine(dir string) {
	if runtime.GOOS != "darwin" {
		return
	}
	if xattr, err := exec.LookPath("xattr"); err == nil {
		_ = exec.Command(xattr, "-dr", "com.apple.quarantine", dir).Run()
	}
}

func (u *Updater) applyUnixImmediate(extractedDir string, entries []string, backupDir string) error {
	stripMacQuarantine(extractedDir)
	for _, name := range []string{"baiz", "start-baiz.command"} {
		candidate := filepath.Join(extractedDir, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			_ = os.Chmod(candidate, 0755)
		}
	}
	if err := swapManagedEntries(u.cfg.AppRoot, extractedDir, backupDir, entries); err != nil {
		return err
	}
	_ = os.RemoveAll(filepath.Dir(extractedDir))

	// Spawn a detached waiter that waits until this process releases the port
	// before executing the newly installed binary with the original arguments.
	pid := os.Getpid()
	script := `pid="$1"; bin="$2"; shift 2; i=0; while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 150 ]; do sleep 0.2; i=$((i+1)); done; exec "$bin" "$@"`
	args := []string{"-c", script, "baiz-relaunch", fmt.Sprintf("%d", pid), u.cfg.Executable}
	args = append(args, u.cfg.Args...)
	cmd := exec.Command("/bin/sh", args...)
	cmd.Dir = u.cfg.AppRoot
	host.Detach(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("程序已更新，但自动重启失败，请手动重新启动：%w", err)
	}
	return nil
}

// swapManagedEntries atomically moves existing managed paths to backupDir and
// moves new paths from extractedDir into appRoot. Any failure rolls back every
// previously swapped entry.
func swapManagedEntries(appRoot, extractedDir, backupDir string, entries []string) error {
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		return fmt.Errorf("创建备份目录失败：%w", err)
	}
	type moved struct {
		rel       string
		hadBackup bool
	}
	var done []moved
	rollback := func() {
		for i := len(done) - 1; i >= 0; i-- {
			m := done[i]
			dst := filepath.Join(appRoot, m.rel)
			_ = os.RemoveAll(dst)
			if m.hadBackup {
				_ = os.Rename(filepath.Join(backupDir, m.rel), dst)
			}
		}
	}
	for _, rel := range entries {
		src := filepath.Join(extractedDir, rel)
		dst := filepath.Join(appRoot, rel)
		bak := filepath.Join(backupDir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			rollback()
			return fmt.Errorf("准备更新目录失败（%s）：%w", rel, err)
		}
		hadBackup := false
		if _, err := os.Lstat(dst); err == nil {
			if err := os.MkdirAll(filepath.Dir(bak), 0700); err != nil {
				rollback()
				return fmt.Errorf("创建备份子目录失败（%s）：%w", rel, err)
			}
			if err := os.Rename(dst, bak); err != nil {
				rollback()
				return fmt.Errorf("备份旧文件失败（%s）：%w", rel, err)
			}
			hadBackup = true
		}
		if err := os.Rename(src, dst); err != nil {
			if hadBackup {
				_ = os.Rename(bak, dst)
			}
			rollback()
			return fmt.Errorf("写入新文件失败（%s）：%w", rel, err)
		}
		done = append(done, moved{rel: rel, hadBackup: hadBackup})
	}
	return nil
}

const windowsApplyUpdateScript = `
param([Parameter(Mandatory=$true)][string]$PlanPath)
$ErrorActionPreference = 'Stop'
$utf8 = [System.Text.Encoding]::UTF8
$plan = [System.IO.File]::ReadAllText($PlanPath, $utf8) | ConvertFrom-Json
try {
  Wait-Process -Id ([int]$plan.parent_pid) -Timeout 30 -ErrorAction SilentlyContinue
} catch {}
Start-Sleep -Milliseconds 300
New-Item -ItemType Directory -Force -Path $plan.backup_dir | Out-Null
$done = New-Object System.Collections.Generic.List[object]
try {
  foreach ($rel in $plan.entries) {
    $src = Join-Path $plan.extracted_dir $rel
    $dst = Join-Path $plan.app_root $rel
    $bak = Join-Path $plan.backup_dir $rel
    $dstParent = Split-Path -Parent $dst
    if ($dstParent -and -not (Test-Path -LiteralPath $dstParent)) {
      New-Item -ItemType Directory -Force -Path $dstParent | Out-Null
    }
    $hadBackup = $false
    if (Test-Path -LiteralPath $dst) {
      $bakParent = Split-Path -Parent $bak
      if ($bakParent -and -not (Test-Path -LiteralPath $bakParent)) {
        New-Item -ItemType Directory -Force -Path $bakParent | Out-Null
      }
      Move-Item -LiteralPath $dst -Destination $bak -Force
      $hadBackup = $true
    }
    Move-Item -LiteralPath $src -Destination $dst -Force
    $done.Add([pscustomobject]@{ rel = $rel; had_backup = $hadBackup })
  }
  Remove-Item -LiteralPath (Split-Path -Parent $plan.extracted_dir) -Recurse -Force -ErrorAction SilentlyContinue
} catch {
  for ($i = $done.Count - 1; $i -ge 0; $i--) {
    $m = $done[$i]
    $dst = Join-Path $plan.app_root $m.rel
    $bak = Join-Path $plan.backup_dir $m.rel
    if (Test-Path -LiteralPath $dst) {
      Remove-Item -LiteralPath $dst -Recurse -Force -ErrorAction SilentlyContinue
    }
    if ($m.had_backup -and (Test-Path -LiteralPath $bak)) {
      Move-Item -LiteralPath $bak -Destination $dst -Force -ErrorAction SilentlyContinue
    }
  }
}
$quotedArgs = @()
foreach ($a in @($plan.args)) {
  $s = [string]$a
  if ($s -match '[\s"]') {
    $escaped = $s -replace '"', '\"'
    $quotedArgs += ('"' + $escaped + '"')
  } else {
    $quotedArgs += $s
  }
}
if ($quotedArgs.Count -gt 0) {
  Start-Process -FilePath $plan.executable -ArgumentList ($quotedArgs -join ' ') -WorkingDirectory $plan.app_root
} else {
  Start-Process -FilePath $plan.executable -WorkingDirectory $plan.app_root
}
`

func (u *Updater) applyWindowsDeferred(extractedDir string, entries []string, backupDir string) error {
	ps, err := exec.LookPath("powershell")
	if err != nil {
		ps, err = exec.LookPath("pwsh")
		if err != nil {
			return fmt.Errorf("未找到 PowerShell，无法在 Windows 下完成自动替换")
		}
	}
	updateBase := filepath.Join(u.cfg.AppRoot, updateDirName)
	planPath := filepath.Join(updateBase, "update-plan.json")
	scriptPath := filepath.Join(updateBase, "apply-update.ps1")
	plan := map[string]any{
		"parent_pid":    os.Getpid(),
		"app_root":      u.cfg.AppRoot,
		"extracted_dir": extractedDir,
		"backup_dir":    backupDir,
		"executable":    u.cfg.Executable,
		"args":          u.cfg.Args,
		"entries":       entries,
	}
	rawPlan, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(planPath, rawPlan, 0600); err != nil {
		return err
	}
	if err := os.WriteFile(scriptPath, []byte(windowsApplyUpdateScript), 0600); err != nil {
		return err
	}
	cmd := exec.Command(ps, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", scriptPath, "-PlanPath", planPath)
	cmd.Dir = u.cfg.AppRoot
	host.Detach(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动更新替换脚本失败：%w", err)
	}
	return nil
}

// cleanupUpdateArtifacts removes leftover staging directories and keeps only
// the newest backup folder so disk usage stays bounded across frequent updates.
func cleanupUpdateArtifacts(appRoot string) {
	base := filepath.Join(appRoot, updateDirName)
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	var backups []string
	for _, entry := range entries {
		name := entry.Name()
		full := filepath.Join(base, name)
		switch {
		case strings.HasPrefix(name, "staging-"), name == "update-plan.json", name == "apply-update.ps1":
			_ = os.RemoveAll(full)
		case strings.HasPrefix(name, "backup-") && entry.IsDir():
			backups = append(backups, name)
		}
	}
	if len(backups) > 1 {
		sort.Strings(backups)
		for _, old := range backups[:len(backups)-1] {
			_ = os.RemoveAll(filepath.Join(base, old))
		}
	}
}
