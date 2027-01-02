//go:build windows

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func grantPrivacyFileACL(path string) {
	sd, err := windows.SecurityDescriptorFromString("D:(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;BU)")
	if err != nil {
		return
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return
	}
	_ = windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	)
}

const maxLocalPrivacyImageBytes = 4 * 1024 * 1024

// LocalPrivacyConfig mirrors frontend/src/bridge/native.ts LocalPrivacyConfig.
type LocalPrivacyConfig struct {
	Mode     string `json:"mode"` // "black" | "brand" | "image"
	Fit      string `json:"fit"`  // "cover" | "contain" | "center"
	HasImage bool   `json:"hasImage"`
}

func resolveLocalPrivacyDir() string {
	if pd := strings.TrimSpace(os.Getenv("ProgramData")); pd != "" {
		dir := filepath.Join(pd, "PlumeDesk")
		if err := os.MkdirAll(dir, 0755); err == nil {
			return dir
		}
	}
	if la := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); la != "" {
		dir := filepath.Join(la, "PlumeDesk")
		_ = os.MkdirAll(dir, 0755)
		return dir
	}
	return os.TempDir()
}

func localPrivacyCfgPath() string {
	return filepath.Join(resolveLocalPrivacyDir(), "privacy.json")
}

func localPrivacyImgPath() string {
	return filepath.Join(resolveLocalPrivacyDir(), "privacy.img")
}

func normPrivacyMode(m string) string {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "brand":
		return "brand"
	case "image":
		return "image"
	default:
		return "black"
	}
}

func normPrivacyFit(f string) string {
	switch strings.ToLower(strings.TrimSpace(f)) {
	case "contain":
		return "contain"
	case "center":
		return "center"
	default:
		return "cover"
	}
}

func readLocalPrivacyConfig() LocalPrivacyConfig {
	cfg := LocalPrivacyConfig{Mode: "black", Fit: "cover"}
	if raw, err := os.ReadFile(localPrivacyCfgPath()); err == nil {
		var tmp struct {
			Mode string `json:"mode"`
			Fit  string `json:"fit"`
		}
		if json.Unmarshal(raw, &tmp) == nil {
			cfg.Mode = normPrivacyMode(tmp.Mode)
			cfg.Fit = normPrivacyFit(tmp.Fit)
		}
	}
	if st, err := os.Stat(localPrivacyImgPath()); err == nil && !st.IsDir() && st.Size() > 0 {
		cfg.HasImage = true
	}
	return cfg
}

func writeLocalPrivacyConfig(mode, fit string) (LocalPrivacyConfig, error) {
	dir := resolveLocalPrivacyDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return readLocalPrivacyConfig(), err
	}
	payload := struct {
		Mode string `json:"mode"`
		Fit  string `json:"fit"`
	}{
		Mode: normPrivacyMode(mode),
		Fit:  normPrivacyFit(fit),
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return readLocalPrivacyConfig(), err
	}
	if err := os.WriteFile(localPrivacyCfgPath(), raw, 0644); err != nil {
		return readLocalPrivacyConfig(), err
	}
	grantPrivacyFileACL(localPrivacyCfgPath())
	return readLocalPrivacyConfig(), nil
}

func saveLocalPrivacyImageB64(b64, fit string) (LocalPrivacyConfig, error) {
	clean := strings.TrimSpace(b64)
	if idx := strings.Index(clean, ","); idx >= 0 && strings.HasPrefix(clean[:idx], "data:") {
		clean = clean[idx+1:]
	}
	data, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		return readLocalPrivacyConfig(), fmt.Errorf("图片编码无效: %w", err)
	}
	if len(data) == 0 || len(data) > maxLocalPrivacyImageBytes {
		return readLocalPrivacyConfig(), fmt.Errorf("图片大小需在 1B ~ 4MB 之间")
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil {
		return readLocalPrivacyConfig(), fmt.Errorf("仅支持 PNG / JPEG / GIF 图片: %w", err)
	}
	dir := resolveLocalPrivacyDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return readLocalPrivacyConfig(), err
	}
	tmp := localPrivacyImgPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return readLocalPrivacyConfig(), err
	}
	if err := os.Rename(tmp, localPrivacyImgPath()); err != nil {
		_ = os.Remove(tmp)
		return readLocalPrivacyConfig(), err
	}
	grantPrivacyFileACL(localPrivacyImgPath())
	return writeLocalPrivacyConfig("image", fit)
}

func clearLocalPrivacyImage() (LocalPrivacyConfig, error) {
	_ = os.Remove(localPrivacyImgPath())
	return writeLocalPrivacyConfig("black", "cover")
}
