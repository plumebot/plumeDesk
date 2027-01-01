package server

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := HashPassword("s3cr3t!")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !VerifyPassword("", hash, "s3cr3t!") {
		t.Fatalf("expected bcrypt verification to succeed")
	}
	if VerifyPassword("", hash, "wrong") {
		t.Fatalf("expected bcrypt verification to reject wrong password")
	}
	if !VerifyPassword("plainpw", "", "plainpw") {
		t.Fatalf("expected plaintext fallback to succeed")
	}
	if VerifyPassword("plainpw", "", "other") {
		t.Fatalf("expected plaintext fallback to reject wrong password")
	}
}

func TestRFC6238TOTP(t *testing.T) {
	// RFC 6238 test secret: "12345678901234567890" -> Base32 GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	ts := time.Unix(59, 0)
	code, err := ComputeTOTP(secret, ts)
	if err != nil {
		t.Fatalf("ComputeTOTP failed: %v", err)
	}
	if code != "287082" {
		t.Fatalf("RFC 6238 vector at t=59: got %s, want 287082", code)
	}
	if !VerifyTOTP(secret, "287082", ts) {
		t.Fatalf("expected exact TOTP to verify")
	}
	if !VerifyTOTP(secret, "287082", ts.Add(25*time.Second)) {
		t.Fatalf("expected TOTP within +1 step skew to verify")
	}
	if VerifyTOTP(secret, "000000", ts) {
		t.Fatalf("expected invalid TOTP to fail")
	}
	if VerifyTOTP(secret, "28708", ts) {
		t.Fatalf("expected short TOTP to fail")
	}

	gen, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret failed: %v", err)
	}
	uri := BuildTOTPAuthURI("PlumeDesk", "admin", gen)
	if !strings.HasPrefix(uri, "otpauth://totp/") || !strings.Contains(uri, gen) {
		t.Fatalf("unexpected otpauth URI: %s", uri)
	}
}

func TestFileConfigRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	in := FileConfig{
		Listen:          ":8443",
		PasswordHash:    "$2a$10$examplehash",
		TOTPSecret:      "JBSWY3DPEHPK3PXP",
		TLSMode:         "selfsigned",
		EnableWeb:       true,
		TURNPort:        3478,
		TURNMinPort:     49160,
		TURNMaxPort:     49259,
		TrustedProxyIPs: []string{"127.0.0.1", "10.0.0.0/8"},
		RateLimit:       RateLimitConfig{MaxFailures: 3, BanSeconds: 120},
		Devices: []KnownDevice{
			{DeviceID: "d1", DeviceName: "MainPC", Note: "客厅主机", MACAddress: "AA:BB:CC:DD:EE:FF", LastSeen: 1700000000},
		},
	}
	if err := SaveFileConfig(p, in); err != nil {
		t.Fatalf("SaveFileConfig: %v", err)
	}
	out, err := LoadFileConfig(p)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if out.Listen != ":8443" || !out.EnableWeb || out.TURNMinPort != 49160 || out.TURNMaxPort != 49259 || len(out.TrustedProxyIPs) != 2 || out.RateLimit.MaxFailures != 3 || len(out.Devices) != 1 || out.Devices[0].MACAddress != "AA:BB:CC:DD:EE:FF" {
		t.Fatalf("config round-trip mismatch: %+v", out)
	}
}

func TestEnsureZeroConfigDefaultEnableWebFalse(t *testing.T) {
	p := filepath.Join(t.TempDir(), "zero.json")
	cfg, created, err := EnsureZeroConfig(p)
	if err != nil {
		t.Fatalf("EnsureZeroConfig: %v", err)
	}
	if !created {
		t.Fatalf("expected config file to be created")
	}
	if cfg.EnableWeb {
		t.Fatalf("expected EnableWeb to default to false")
	}
}

func TestDeployExampleConfigValid(t *testing.T) {
	cfg, err := LoadFileConfig("../../deploy/config.example.json")
	if err != nil {
		t.Fatalf("LoadFileConfig(config.example.json): %v", err)
	}
	if cfg.Listen == "" || cfg.TURNPort <= 0 || cfg.TURNMinPort <= 0 || cfg.TURNMaxPort < cfg.TURNMinPort || len(cfg.TrustedProxyIPs) == 0 || cfg.RateLimit.MaxFailures <= 0 {
		t.Fatalf("unexpected example config values: %+v", cfg)
	}
}

func TestSecurityEmptyPasswordAndRandomAndReplay(t *testing.T) {
	if VerifyPassword("", "", "") {
		t.Fatalf("expected empty password config to reject empty candidate")
	}
	if VerifyPassword("", "", "anything") {
		t.Fatalf("expected empty password config to reject non-empty candidate")
	}
	longCand := strings.Repeat("a", 73)
	hash, err := HashPassword("validpw")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if VerifyPassword("", hash, longCand) {
		t.Fatalf("expected >72 byte password to be rejected for bcrypt")
	}

	pw1, err := GenerateRandomPassword(20)
	if err != nil || len(pw1) != 20 {
		t.Fatalf("GenerateRandomPassword failed: len=%d err=%v", len(pw1), err)
	}
	pw2, err := GenerateRandomPassword(20)
	if err != nil || pw2 == pw1 {
		t.Fatalf("expected distinct random passwords, got %q and %q", pw1, pw2)
	}

	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	ts := time.Unix(1700000000, 0)
	code, err := ComputeTOTP(secret, ts)
	if err != nil {
		t.Fatalf("ComputeTOTP: %v", err)
	}
	guard := NewTOTPReplayGuard()
	if !guard.Consume(secret, code, ts) {
		t.Fatalf("expected first TOTP consumption to succeed")
	}
	if guard.Consume(secret, code, ts) {
		t.Fatalf("expected replayed TOTP in same step to be rejected")
	}
	if guard.Consume(secret, code, ts.Add(15*time.Second)) {
		t.Fatalf("expected replayed TOTP within skew window to be rejected")
	}
	nextCode, _ := ComputeTOTP(secret, ts.Add(30*time.Second))
	if nextCode != code && !guard.Consume(secret, nextCode, ts.Add(30*time.Second)) {
		t.Fatalf("expected next step TOTP to succeed")
	}
}
