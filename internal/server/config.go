package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Default zero-config server parameters.
const (
	DefaultInitialPassword = "mypassword"
	DefaultListenAddr      = ":8443"
	DefaultServerName      = "PlumeDesk Server"
	DefaultAccountName     = "admin"
)

// KnownDevice stores persistent metadata for online and offline devices (including WOL MAC).
type KnownDevice struct {
	DeviceID      string `json:"device_id"`
	DeviceName    string `json:"device_name"`
	Note          string `json:"note,omitempty"`
	Group         string `json:"group,omitempty"`
	MACAddress    string `json:"mac_address,omitempty"`
	Width         int    `json:"width,omitempty"`
	Height        int    `json:"height,omitempty"`
	Encoder       string `json:"encoder,omitempty"`
	HEVCSupported bool   `json:"hevc_supported,omitempty"`
	LastSeen      int64  `json:"last_seen,omitempty"`
}

// RateLimitConfig controls login brute-force protection.
type RateLimitConfig struct {
	MaxFailures int `json:"max_failures,omitempty"` // default 5
	BanSeconds  int `json:"ban_seconds,omitempty"`  // default 300
}

// FileConfig is the optional single-file JSON configuration for plume-server.
type FileConfig struct {
	ServerName         string          `json:"server_name,omitempty"`
	AccountName        string          `json:"account_name,omitempty"`
	Listen             string          `json:"listen,omitempty"`
	Password           string          `json:"password,omitempty"`
	PasswordHash       string          `json:"password_hash,omitempty"`
	MustChangePassword bool            `json:"must_change_password,omitempty"`
	SessionSecret      string          `json:"session_secret,omitempty"`
	TokenGen           int64           `json:"token_gen,omitempty"`
	HostToken          string          `json:"host_token,omitempty"`
	HostTokenHash      string          `json:"host_token_hash,omitempty"`
	AllowedOrigins     []string        `json:"allowed_origins,omitempty"`
	TOTPSecret         string          `json:"totp_secret,omitempty"`
	TOTPRecoveryHashes []string        `json:"totp_recovery_hashes,omitempty"`
	TLSMode            string          `json:"tls_mode,omitempty"`
	Domain             string          `json:"domain,omitempty"`
	CertDir            string          `json:"cert_dir,omitempty"`
	EnableWeb          bool            `json:"enable_web,omitempty"`
	TURNPort           int             `json:"turn_port,omitempty"`
	TURNMinPort        int             `json:"turn_min_port,omitempty"`
	TURNMaxPort        int             `json:"turn_max_port,omitempty"`
	TURNPublicIP       string          `json:"turn_public_ip,omitempty"`
	TURNSecret         string          `json:"turn_secret,omitempty"`
	TrustedProxyIPs    []string        `json:"trusted_proxy_ips,omitempty"`
	AuditLog           string          `json:"audit_log,omitempty"`
	RateLimit          RateLimitConfig `json:"rate_limit,omitempty"`
	Devices            []KnownDevice   `json:"devices,omitempty"`
}

func randomHexBytes(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// EnsureZeroConfig loads path when it exists (filling any missing auto-generated
// secrets and persisting back) or initializes a new config file with default
// password "mypassword" (stored strictly as a bcrypt hash, never plaintext) and
// must_change_password=true. Returns (cfg, created, err).
func EnsureZeroConfig(path string) (FileConfig, bool, error) {
	cfg, err := LoadFileConfig(path)
	if err == nil {
		dirty := false
		if cfg.ServerName == "" {
			cfg.ServerName = DefaultServerName
			dirty = true
		}
		if cfg.AccountName == "" {
			cfg.AccountName = DefaultAccountName
			dirty = true
		}
		if cfg.Listen == "" {
			cfg.Listen = DefaultListenAddr
			dirty = true
		}
		if cfg.TLSMode == "" {
			cfg.TLSMode = "off"
			dirty = true
		}
		if cfg.Password == "" && cfg.PasswordHash == "" {
			h, herr := HashPassword(DefaultInitialPassword)
			if herr != nil {
				return FileConfig{}, false, herr
			}
			cfg.PasswordHash = h
			cfg.MustChangePassword = true
			dirty = true
		}
		if cfg.SessionSecret == "" {
			sec, rerr := randomHexBytes(32)
			if rerr != nil {
				return FileConfig{}, false, rerr
			}
			cfg.SessionSecret = sec
			dirty = true
		}
		if cfg.TURNSecret == "" {
			sec, rerr := randomHexBytes(16)
			if rerr != nil {
				return FileConfig{}, false, rerr
			}
			cfg.TURNSecret = sec
			dirty = true
		}
		if cfg.HostToken == "" && cfg.HostTokenHash == "" {
			ht, rerr := GenerateRandomPassword(24)
			if rerr != nil {
				return FileConfig{}, false, rerr
			}
			cfg.HostToken = ht
			dirty = true
		}
		if cfg.TURNPort <= 0 {
			cfg.TURNPort = 3478
			dirty = true
		}
		if cfg.TURNMinPort == 0 {
			cfg.TURNMinPort = DefaultTURNMinPort
			dirty = true
		}
		if cfg.TURNMaxPort == 0 {
			cfg.TURNMaxPort = DefaultTURNMaxPort
			dirty = true
		}
		if cfg.RateLimit.MaxFailures <= 0 {
			cfg.RateLimit.MaxFailures = 5
			dirty = true
		}
		if cfg.RateLimit.BanSeconds <= 0 {
			cfg.RateLimit.BanSeconds = 300
			dirty = true
		}
		if dirty {
			if serr := SaveFileConfig(path, cfg); serr != nil {
				return FileConfig{}, false, serr
			}
		}
		return cfg, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return FileConfig{}, false, err
	}

	pwHash, herr := HashPassword(DefaultInitialPassword)
	if herr != nil {
		return FileConfig{}, false, herr
	}
	sessSec, rerr := randomHexBytes(32)
	if rerr != nil {
		return FileConfig{}, false, rerr
	}
	turnSec, rerr := randomHexBytes(16)
	if rerr != nil {
		return FileConfig{}, false, rerr
	}
	hostTok, rerr := GenerateRandomPassword(24)
	if rerr != nil {
		return FileConfig{}, false, rerr
	}

	cfg = FileConfig{
		ServerName:         DefaultServerName,
		AccountName:        DefaultAccountName,
		Listen:             DefaultListenAddr,
		PasswordHash:       pwHash,
		MustChangePassword: true,
		SessionSecret:      sessSec,
		HostToken:          hostTok,
		TLSMode:            "off",
		CertDir:            filepath.Join(filepath.Dir(path), "certs"),
		TURNPort:           3478,
		TURNMinPort:        DefaultTURNMinPort,
		TURNMaxPort:        DefaultTURNMaxPort,
		TURNSecret:         turnSec,
		RateLimit: RateLimitConfig{
			MaxFailures: 5,
			BanSeconds:  300,
		},
		Devices: []KnownDevice{},
	}
	if serr := SaveFileConfig(path, cfg); serr != nil {
		return FileConfig{}, false, serr
	}
	return cfg, true, nil
}

// LoadFileConfig reads and parses a JSON config file.
func LoadFileConfig(path string) (FileConfig, error) {
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
			log.Printf("[server] warning: config file %s has permissive mode %#o (recommend 0600)", path, fi.Mode().Perm())
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return FileConfig{}, err
	}
	var cfg FileConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return FileConfig{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

// SaveFileConfig atomically writes cfg to path using a temp file and rename.
func SaveFileConfig(path string, cfg FileConfig) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".plume-config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	_ = os.Chmod(tmpName, 0600)
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// HashPassword hashes a plaintext password with bcrypt.
func HashPassword(plain string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

const passwordAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// GenerateRandomPassword creates an unbiased cryptographically random password.
func GenerateRandomPassword(length int) (string, error) {
	if length <= 0 {
		length = 20
	}
	maxIdx := big.NewInt(int64(len(passwordAlphabet)))
	out := make([]byte, length)
	for i := range out {
		n, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			return "", err
		}
		out[i] = passwordAlphabet[n.Int64()]
	}
	return string(out), nil
}

// VerifyPassword checks candidate against hashExpected (bcrypt) when non-empty,
// otherwise falls back to constant-time comparison with plainExpected.
func VerifyPassword(plainExpected, hashExpected, candidate string) bool {
	if len(candidate) > 1024 {
		return false
	}
	if hashExpected != "" {
		if len(candidate) > 72 {
			return false
		}
		return bcrypt.CompareHashAndPassword([]byte(hashExpected), []byte(candidate)) == nil
	}
	if plainExpected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(plainExpected)) == 1
}

var totpBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateTOTPSecret returns a random 160-bit Base32 secret (RFC 6238 compatible).
func GenerateTOTPSecret() (string, error) {
	var b [20]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return totpBase32.EncodeToString(b[:]), nil
}

func decodeTOTPSecret(secret string) ([]byte, error) {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(secret), " ", ""))
	s = strings.TrimRight(s, "=")
	return totpBase32.DecodeString(s)
}

func computeTOTPStep(key []byte, counter uint64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)

	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)

	offset := sum[len(sum)-1] & 0x0F
	code := (uint32(sum[offset]&0x7F) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])
	return fmt.Sprintf("%06d", code%1000000)
}

// ComputeTOTP computes a 6-digit RFC 6238 TOTP code (HMAC-SHA1, 30-second step).
func ComputeTOTP(secret string, t time.Time) (string, error) {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	if t.Unix() < 0 {
		return "", fmt.Errorf("invalid timestamp for totp: %d", t.Unix())
	}
	return computeTOTPStep(key, uint64(t.Unix()/30)), nil
}

// MatchTOTP validates a 6-digit TOTP code with ±1 step (±30s) clock skew tolerance
// and returns the matched 30-second time step.
func MatchTOTP(secret, code string, now time.Time) (int64, bool) {
	code = strings.TrimSpace(code)
	if len(code) != 6 || now.Unix() < 0 {
		return 0, false
	}
	for i := 0; i < 6; i++ {
		if code[i] < '0' || code[i] > '9' {
			return 0, false
		}
	}
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return 0, false
	}
	for _, delta := range []time.Duration{0, -30 * time.Second, 30 * time.Second} {
		step := now.Add(delta).Unix() / 30
		if step < 0 {
			continue
		}
		expected := computeTOTPStep(key, uint64(step))
		if subtle.ConstantTimeCompare([]byte(expected), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// VerifyTOTP validates a 6-digit TOTP code with ±1 step (±30s) clock skew tolerance.
func VerifyTOTP(secret, code string, now time.Time) bool {
	_, ok := MatchTOTP(secret, code, now)
	return ok
}

type totpReplayKey struct {
	secretHash [8]byte
	step       int64
}

func totpSecretFingerprint(secret string) [8]byte {
	norm := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(secret), " ", ""))
	norm = strings.TrimRight(norm, "=")
	sum := sha256.Sum256([]byte(norm))
	var fp [8]byte
	copy(fp[:], sum[:8])
	return fp
}

// TOTPReplayGuard tracks recently consumed TOTP (secret fingerprint, time step)
// pairs to prevent replay within the skew window across secret rotations.
type TOTPReplayGuard struct {
	mu       sync.Mutex
	consumed map[totpReplayKey]bool
}

// NewTOTPReplayGuard creates an empty TOTPReplayGuard.
func NewTOTPReplayGuard() *TOTPReplayGuard {
	return &TOTPReplayGuard{
		consumed: make(map[totpReplayKey]bool),
	}
}

func (g *TOTPReplayGuard) consumeStep(secret string, step, refStep int64) bool {
	if g == nil {
		return true
	}
	key := totpReplayKey{
		secretHash: totpSecretFingerprint(secret),
		step:       step,
	}
	minStep := refStep - 3
	g.mu.Lock()
	defer g.mu.Unlock()
	for k := range g.consumed {
		if k.step < minStep {
			delete(g.consumed, k)
		}
	}
	if g.consumed[key] {
		return false
	}
	g.consumed[key] = true
	return true
}

// ConsumeForSecret marks the given (secret fingerprint, time step) pair as used.
// Returns false if that pair has already been consumed.
func (g *TOTPReplayGuard) ConsumeForSecret(secret string, step int64) bool {
	return g.consumeStep(secret, step, step)
}

// Consume verifies code against secret and marks the matched 30-second step as used.
// Returns false if the code is invalid or its time step has already been consumed.
func (g *TOTPReplayGuard) Consume(secret, code string, now time.Time) bool {
	step, ok := MatchTOTP(secret, code, now)
	if !ok {
		return false
	}
	return g.consumeStep(secret, step, now.Unix()/30)
}

// BuildTOTPAuthURI creates an otpauth:// URI suitable for authenticator apps.
func BuildTOTPAuthURI(issuer, account, secret string) string {
	label := url.PathEscape(issuer + ":" + account)
	q := url.Values{}
	q.Set("secret", strings.ToUpper(strings.TrimSpace(secret)))
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	return fmt.Sprintf("otpauth://totp/%s?%s", label, q.Encode())
}

const recoveryAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func normalizeRecoveryCode(code string) string {
	s := strings.ToUpper(strings.TrimSpace(code))
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	return s
}

func hashRecoveryCode(saltHex, normalized string) string {
	mac := hmac.New(sha256.New, []byte(saltHex))
	mac.Write([]byte(normalized))
	return "s256:" + saltHex + ":" + hex.EncodeToString(mac.Sum(nil))
}

// GenerateRecoveryCodes generates count one-time 2FA recovery codes (XXXX-XXXX)
// and their salted SHA-256 hashes for persistence.
func GenerateRecoveryCodes(count int) (plain []string, hashes []string, err error) {
	if count <= 0 {
		count = 8
	}
	maxIdx := big.NewInt(int64(len(recoveryAlphabet)))
	plain = make([]string, 0, count)
	hashes = make([]string, 0, count)
	for i := 0; i < count; i++ {
		var chars [8]byte
		for j := range chars {
			n, rerr := rand.Int(rand.Reader, maxIdx)
			if rerr != nil {
				return nil, nil, rerr
			}
			chars[j] = recoveryAlphabet[n.Int64()]
		}
		norm := string(chars[:])
		display := norm[:4] + "-" + norm[4:]
		salt, rerr := randomHexBytes(16)
		if rerr != nil {
			return nil, nil, rerr
		}
		plain = append(plain, display)
		hashes = append(hashes, hashRecoveryCode(salt, norm))
	}
	return plain, hashes, nil
}

// VerifyAndConsumeRecoveryCode checks candidate (case/hyphen insensitive) against
// hashes using constant-time comparison. If matched, it returns the remaining slice
// with the consumed hash removed and ok=true.
func VerifyAndConsumeRecoveryCode(hashes []string, candidate string) ([]string, bool) {
	norm := normalizeRecoveryCode(candidate)
	if len(norm) != 8 || len(hashes) == 0 {
		return hashes, false
	}
	matchedIdx := -1
	for i, entry := range hashes {
		parts := strings.Split(entry, ":")
		if len(parts) != 3 || parts[0] != "s256" {
			continue
		}
		expected := hashRecoveryCode(parts[1], norm)
		if subtle.ConstantTimeCompare([]byte(expected), []byte(entry)) == 1 && matchedIdx == -1 {
			matchedIdx = i
		}
	}
	if matchedIdx == -1 {
		return hashes, false
	}
	remaining := make([]string, 0, len(hashes)-1)
	remaining = append(remaining, hashes[:matchedIdx]...)
	remaining = append(remaining, hashes[matchedIdx+1:]...)
	return remaining, true
}
