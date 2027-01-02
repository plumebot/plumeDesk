package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	sessionTokenPrefix = "pd1."
	tokenScopeOnboard  = "onboarding"
	tokenScopeFull     = "full"
	onboardingTokenTTL = 15 * time.Minute
	fullTokenTTL       = 30 * 24 * time.Hour
	maxAPIRequestBytes = 16 * 1024
)

type sessionClaims struct {
	Sub   string `json:"sub"`
	Scope string `json:"scope"`
	Exp   int64  `json:"exp"`
	Gen   int64  `json:"gen"`
	JTI   string `json:"jti"`
}

// APIOptions supplies optional runtime callbacks for REST management endpoints.
type APIOptions struct {
	OnTURNUpdate func(publicIP string) error
}

func (h *Hub) issueSessionToken(sub, scope string, ttl time.Duration) (string, int64, error) {
	var jtiBuf [12]byte
	if _, err := rand.Read(jtiBuf[:]); err != nil {
		return "", 0, err
	}
	exp := time.Now().Add(ttl).Unix()
	h.authMu.RLock()
	sec := h.sessionSecret
	gen := h.tokenGen
	h.authMu.RUnlock()

	claims := sessionClaims{
		Sub:   sub,
		Scope: scope,
		Exp:   exp,
		Gen:   gen,
		JTI:   hex.EncodeToString(jtiBuf[:]),
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", 0, err
	}
	p64 := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(sec))
	mac.Write([]byte(sessionTokenPrefix + p64))
	sig64 := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return sessionTokenPrefix + p64 + "." + sig64, exp, nil
}

func (h *Hub) verifySessionToken(tok string) (sessionClaims, bool) {
	if !strings.HasPrefix(tok, sessionTokenPrefix) {
		return sessionClaims{}, false
	}
	rest := strings.TrimPrefix(tok, sessionTokenPrefix)
	parts := strings.Split(rest, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return sessionClaims{}, false
	}
	p64, sig64 := parts[0], parts[1]
	sig, err := base64.RawURLEncoding.DecodeString(sig64)
	if err != nil {
		return sessionClaims{}, false
	}

	now := time.Now().Unix()
	h.authMu.RLock()
	sec := h.sessionSecret
	gen := h.tokenGen
	h.authMu.RUnlock()

	mac := hmac.New(sha256.New, []byte(sec))
	mac.Write([]byte(sessionTokenPrefix + p64))
	expected := mac.Sum(nil)
	if !hmac.Equal(expected, sig) {
		return sessionClaims{}, false
	}

	payload, err := base64.RawURLEncoding.DecodeString(p64)
	if err != nil {
		return sessionClaims{}, false
	}
	var claims sessionClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return sessionClaims{}, false
	}
	if claims.Exp <= now || claims.Gen != gen || claims.JTI == "" {
		return sessionClaims{}, false
	}
	if claims.Scope != tokenScopeFull && claims.Scope != tokenScopeOnboard {
		return sessionClaims{}, false
	}

	h.authMu.RLock()
	_, revoked := h.revokedTokens[claims.JTI]
	h.authMu.RUnlock()
	if revoked {
		return sessionClaims{}, false
	}
	return claims, true
}

func (h *Hub) revokeToken(jti string, exp int64) {
	if jti == "" {
		return
	}
	now := time.Now().Unix()
	h.authMu.Lock()
	for k, e := range h.revokedTokens {
		if e < now {
			delete(h.revokedTokens, k)
		}
	}
	h.revokedTokens[jti] = exp
	h.authMu.Unlock()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"ok":      false,
		"code":    code,
		"message": msg,
	})
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) && (r.ContentLength == 0 || r.ContentLength == -1) {
			return true
		}
		writeAPIErr(w, http.StatusBadRequest, "bad_json", "请求参数格式无效")
		return false
	}
	return true
}

func (h *Hub) withAPICORS(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			if !checkWSOrigin(r, h.cfg.AllowedOrigins) {
				if r.Method == http.MethodOptions {
					writeAPIErr(w, http.StatusForbidden, "origin_forbidden", "cross-origin request rejected")
					return
				}
				next(w, r)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			w.Header().Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

func extractBearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func (h *Hub) requireAuth(w http.ResponseWriter, r *http.Request, requireFull bool) (sessionClaims, bool) {
	tok := extractBearerToken(r)
	if tok == "" {
		writeAPIErr(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return sessionClaims{}, false
	}
	claims, ok := h.verifySessionToken(tok)
	if !ok {
		writeAPIErr(w, http.StatusUnauthorized, "token_invalid", "会话已过期，请重新登录")
		return sessionClaims{}, false
	}
	if requireFull && (claims.Scope != tokenScopeFull || h.MustChangePassword()) {
		writeAPIErr(w, http.StatusForbidden, "must_change_password", "首次登录请先修改默认密码")
		return sessionClaims{}, false
	}
	return claims, true
}

func (h *Hub) persistConfig(mutator func(*FileConfig)) error {
	if h.cfg.OnConfigChangeErr != nil {
		if err := h.cfg.OnConfigChangeErr(mutator); err != nil {
			log.Printf("[api] persist config failed: %v", err)
			return err
		}
		return nil
	}
	if h.cfg.OnConfigChange != nil {
		h.cfg.OnConfigChange(mutator)
	}
	return nil
}

func (h *Hub) verifySecondFactorLocked(totpSecret string, recHashes []string, totpCode, recoveryCode string) (consumedRecovery bool, remaining []string, ok bool) {
	if totpSecret == "" {
		return false, recHashes, true
	}
	if strings.TrimSpace(totpCode) != "" {
		if h.totpReplay.Consume(totpSecret, totpCode, time.Now()) {
			return false, recHashes, true
		}
	}
	if strings.TrimSpace(recoveryCode) != "" {
		rem, matched := VerifyAndConsumeRecoveryCode(recHashes, recoveryCode)
		if matched {
			return true, rem, true
		}
	}
	return false, recHashes, false
}

// RegisterAPI mounts the REST account, 2FA, server-settings, and device-meta endpoints.
func (h *Hub) RegisterAPI(mux *http.ServeMux, opts APIOptions) {
	mux.HandleFunc("/api/server-info", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		h.authMu.RLock()
		info := map[string]any{
			"version":              h.version,
			"server_name":          h.serverName,
			"account_name":         h.accountName,
			"totp_required":        strings.TrimSpace(h.totpSecret) != "",
			"must_change_password": h.mustChangePassword,
			"turn_enabled":         strings.TrimSpace(h.turnIP) != "",
			"turn_public_ip":       h.turnIP,
			"turn_port":            h.cfg.TURNPort,
			"tls_mode":             h.tlsMode,
		}
		h.authMu.RUnlock()
		writeJSON(w, http.StatusOK, info)
	}))

	mux.HandleFunc("/api/auth/login", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		var req struct {
			Password     string `json:"password"`
			TOTP         string `json:"totp"`
			RecoveryCode string `json:"recovery_code"`
		}
		if !decodeJSONBody(w, r, &req) {
			return
		}
		ip := resolveClientIP(r, h.trustedProxies)
		now := time.Now()
		if h.cfg.RateLimiter != nil {
			if ok, retry := h.cfg.RateLimiter.Allow(ip, now); !ok {
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				h.cfg.Audit.Log(AuditEvent{Event: "auth_banned", IP: ip, Role: protoRoleClientLabel, Detail: fmt.Sprintf("api_login retry_after=%ds", secs)})
				writeAPIErr(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("尝试次数过多，请 %d 秒后再试", secs))
				return
			}
		}

		h.authMu.RLock()
		plainPW, hashPW := h.password, h.passwordHash
		totpSecret := h.totpSecret
		mustChange := h.mustChangePassword
		accountName := h.accountName
		serverName := h.serverName
		h.authMu.RUnlock()

		if totpSecret != "" {
			if ok, retry := h.totpLimiter.Allow("__global_totp__", now); !ok {
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				writeAPIErr(w, http.StatusTooManyRequests, "totp_rate_limited", fmt.Sprintf("全局动态验证码错误次数过多，请 %d 秒后再试", secs))
				return
			}
		}

		select {
		case h.authSem <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		// Re-check rate limits after queuing on authSem.
		reNow := time.Now()
		if h.cfg.RateLimiter != nil {
			if ok, retry := h.cfg.RateLimiter.Allow(ip, reNow); !ok {
				<-h.authSem
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				h.cfg.Audit.Log(AuditEvent{Event: "auth_banned", IP: ip, Role: protoRoleClientLabel, Detail: fmt.Sprintf("api_login retry_after=%ds", secs)})
				writeAPIErr(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("尝试次数过多，请 %d 秒后再试", secs))
				return
			}
		}
		if totpSecret != "" {
			if ok, retry := h.totpLimiter.Allow("__global_totp__", reNow); !ok {
				<-h.authSem
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				writeAPIErr(w, http.StatusTooManyRequests, "totp_rate_limited", fmt.Sprintf("全局动态验证码错误次数过多，请 %d 秒后再试", secs))
				return
			}
		}

		pwOK := VerifyPassword(plainPW, hashPW, req.Password)
		<-h.authSem
		if !pwOK {
			banned, retry := false, time.Duration(0)
			if h.cfg.RateLimiter != nil {
				banned, retry = h.cfg.RateLimiter.RecordFailure(ip, time.Now())
			}
			h.cfg.Audit.Log(AuditEvent{Event: "auth_fail", IP: ip, Role: protoRoleClientLabel, Detail: "api_bad_password"})
			msg := "密码错误"
			if banned {
				msg = fmt.Sprintf("密码错误次数过多，已临时封禁 %d 秒", int(retry.Seconds()))
			}
			writeAPIErr(w, http.StatusUnauthorized, "bad_password", msg)
			return
		}

		h.authMu.Lock()
		curTOTPSecret := h.totpSecret
		consumed := false
		var remaining []string
		twoFAOK := true
		if curTOTPSecret != "" {
			consumed, remaining, twoFAOK = h.verifySecondFactorLocked(curTOTPSecret, h.totpRecoveryHashes, req.TOTP, req.RecoveryCode)
			if consumed && twoFAOK {
				h.totpRecoveryHashes = remaining
			}
		}
		totpEnabled := curTOTPSecret != ""
		mustChange = h.mustChangePassword
		accountName = h.accountName
		serverName = h.serverName
		h.authMu.Unlock()

		if totpEnabled {
			if !twoFAOK {
				banned, retry := false, time.Duration(0)
				if h.cfg.RateLimiter != nil {
					banned, retry = h.cfg.RateLimiter.RecordFailure(ip, time.Now())
				}
				_, _ = h.totpLimiter.RecordFailure("__global_totp__", time.Now())
				h.cfg.Audit.Log(AuditEvent{Event: "auth_fail", IP: ip, Role: protoRoleClientLabel, Detail: "api_bad_totp"})
				msg := "动态验证码 (TOTP) 或恢复码错误"
				if banned {
					msg = fmt.Sprintf("验证失败次数过多，已临时封禁 %d 秒", int(retry.Seconds()))
				}
				writeAPIErr(w, http.StatusUnauthorized, "bad_totp", msg)
				return
			}
			h.totpLimiter.RecordSuccess("__global_totp__")
			if consumed {
				remCopy := append([]string(nil), remaining...)
				if err := h.persistConfig(func(fc *FileConfig) {
					fc.TOTPRecoveryHashes = remCopy
				}); err != nil {
					writeAPIErr(w, http.StatusInternalServerError, "persist_failed", "保存安全配置失败")
					return
				}
				h.cfg.Audit.Log(AuditEvent{Event: "totp_recovery_used", IP: ip, Role: protoRoleClientLabel})
			}
		}

		if h.cfg.RateLimiter != nil {
			h.cfg.RateLimiter.RecordSuccess(ip)
		}

		scope := tokenScopeFull
		ttl := fullTokenTTL
		if mustChange {
			scope = tokenScopeOnboard
			ttl = onboardingTokenTTL
		}
		tok, exp, err := h.issueSessionToken(accountName, scope, ttl)
		if err != nil {
			writeAPIErr(w, http.StatusInternalServerError, "token_error", "签发会话令牌失败")
			return
		}
		h.cfg.Audit.Log(AuditEvent{Event: "api_login_ok", IP: ip, Role: protoRoleClientLabel, Detail: "scope=" + scope})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                   true,
			"token":                tok,
			"scope":                scope,
			"expires_at":           exp,
			"must_change_password": mustChange,
			"totp_enabled":         totpEnabled,
			"account_name":         accountName,
			"server_name":          serverName,
		})
	}))

	mux.HandleFunc("/api/auth/logout", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		claims, ok := h.requireAuth(w, r, false)
		if !ok {
			return
		}
		var req struct {
			All bool `json:"all"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)).Decode(&req)
		if req.All {
			h.authMu.Lock()
			prevGen := h.tokenGen
			prevRevoked := h.revokedTokens
			h.tokenGen++
			newGen := h.tokenGen
			h.revokedTokens = make(map[string]int64)
			h.authMu.Unlock()
			if err := h.persistConfig(func(fc *FileConfig) {
				fc.TokenGen = newGen
			}); err != nil {
				h.authMu.Lock()
				h.tokenGen = prevGen
				h.revokedTokens = prevRevoked
				h.authMu.Unlock()
				writeAPIErr(w, http.StatusInternalServerError, "persist_failed", "保存会话状态失败")
				return
			}
			h.closeAllClientWS()
		} else {
			h.revokeToken(claims.JTI, claims.Exp)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("/api/account/profile", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		claims, ok := h.requireAuth(w, r, false)
		if !ok {
			return
		}
		h.authMu.RLock()
		resp := map[string]any{
			"ok":                   true,
			"scope":                claims.Scope,
			"version":              h.version,
			"server_name":          h.serverName,
			"account_name":         h.accountName,
			"must_change_password": h.mustChangePassword,
			"totp_enabled":         strings.TrimSpace(h.totpSecret) != "",
			"turn_public_ip":       h.turnIP,
			"turn_port":            h.cfg.TURNPort,
			"tls_mode":             h.tlsMode,
			"recovery_remaining":   len(h.totpRecoveryHashes),
		}
		if claims.Scope == tokenScopeFull && !h.mustChangePassword {
			resp["host_token"] = h.hostToken
			resp["host_token_hashed"] = h.hostToken == "" && h.hostTokenHash != ""
		}
		h.authMu.RUnlock()
		writeJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("/api/account/change-password", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, false); !ok {
			return
		}
		var req struct {
			CurrentPassword string `json:"current_password"`
			NewPassword     string `json:"new_password"`
		}
		if !decodeJSONBody(w, r, &req) {
			return
		}
		ip := resolveClientIP(r, h.trustedProxies)
		now := time.Now()
		if h.cfg.RateLimiter != nil {
			if ok, retry := h.cfg.RateLimiter.Allow(ip, now); !ok {
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				h.cfg.Audit.Log(AuditEvent{Event: "auth_banned", IP: ip, Role: protoRoleClientLabel, Detail: fmt.Sprintf("api_change_pw retry_after=%ds", secs)})
				writeAPIErr(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("尝试次数过多，请 %d 秒后再试", secs))
				return
			}
		}

		h.authMu.RLock()
		plainPW, hashPW := h.password, h.passwordHash
		accountName := h.accountName
		totpEnabled := strings.TrimSpace(h.totpSecret) != ""
		hostTok := h.hostToken
		h.authMu.RUnlock()

		select {
		case h.authSem <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		if h.cfg.RateLimiter != nil {
			if ok, retry := h.cfg.RateLimiter.Allow(ip, time.Now()); !ok {
				<-h.authSem
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				h.cfg.Audit.Log(AuditEvent{Event: "auth_banned", IP: ip, Role: protoRoleClientLabel, Detail: fmt.Sprintf("api_change_pw retry_after=%ds", secs)})
				writeAPIErr(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("尝试次数过多，请 %d 秒后再试", secs))
				return
			}
		}
		curOK := VerifyPassword(plainPW, hashPW, req.CurrentPassword)
		<-h.authSem
		if !curOK {
			banned, retry := false, time.Duration(0)
			if h.cfg.RateLimiter != nil {
				banned, retry = h.cfg.RateLimiter.RecordFailure(ip, time.Now())
			}
			h.cfg.Audit.Log(AuditEvent{Event: "auth_fail", IP: ip, Role: protoRoleClientLabel, Detail: "api_change_pw_bad_current"})
			msg := "当前密码错误"
			if banned {
				msg = fmt.Sprintf("密码错误次数过多，已临时封禁 %d 秒", int(retry.Seconds()))
			}
			writeAPIErr(w, http.StatusBadRequest, "bad_current_password", msg)
			return
		}
		if len(req.NewPassword) < 8 {
			writeAPIErr(w, http.StatusBadRequest, "password_too_short", "新密码长度至少为 8 位")
			return
		}
		if len(req.NewPassword) > 72 {
			writeAPIErr(w, http.StatusBadRequest, "password_too_long", "新密码长度不能超过 72 字节")
			return
		}
		if req.NewPassword == DefaultInitialPassword {
			writeAPIErr(w, http.StatusBadRequest, "default_password_forbidden", "禁止继续使用默认密码 mypassword")
			return
		}
		if req.NewPassword == req.CurrentPassword {
			writeAPIErr(w, http.StatusBadRequest, "password_unchanged", "新密码不能与当前密码相同")
			return
		}

		newHash, err := HashPassword(req.NewPassword)
		if err != nil {
			writeAPIErr(w, http.StatusInternalServerError, "hash_error", "生成密码哈希失败")
			return
		}

		h.authMu.Lock()
		prevPW, prevHash := h.password, h.passwordHash
		prevMustChange := h.mustChangePassword
		prevGen := h.tokenGen
		prevRevoked := h.revokedTokens
		h.password = ""
		h.passwordHash = newHash
		h.mustChangePassword = false
		h.tokenGen++
		newGen := h.tokenGen
		h.revokedTokens = make(map[string]int64)
		h.authMu.Unlock()

		if err := h.persistConfig(func(fc *FileConfig) {
			fc.Password = ""
			fc.PasswordHash = newHash
			fc.MustChangePassword = false
			fc.TokenGen = newGen
		}); err != nil {
			h.authMu.Lock()
			h.password = prevPW
			h.passwordHash = prevHash
			h.mustChangePassword = prevMustChange
			h.tokenGen = prevGen
			h.revokedTokens = prevRevoked
			h.authMu.Unlock()
			writeAPIErr(w, http.StatusInternalServerError, "persist_failed", "保存密码配置失败")
			return
		}

		if h.cfg.RateLimiter != nil {
			h.cfg.RateLimiter.RecordSuccess(ip)
		}
		h.closeAllClientWS()
		h.cfg.Audit.Log(AuditEvent{Event: "password_changed", IP: ip, Role: protoRoleClientLabel})

		tok, exp, err := h.issueSessionToken(accountName, tokenScopeFull, fullTokenTTL)
		if err != nil {
			writeAPIErr(w, http.StatusInternalServerError, "token_error", "签发新会话令牌失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                   true,
			"token":                tok,
			"scope":                tokenScopeFull,
			"expires_at":           exp,
			"must_change_password": false,
			"totp_enabled":         totpEnabled,
			"host_token":           hostTok,
		})
	}))

	mux.HandleFunc("/api/account/totp/prepare", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, true); !ok {
			return
		}
		sec, err := GenerateTOTPSecret()
		if err != nil {
			writeAPIErr(w, http.StatusInternalServerError, "totp_error", "生成 TOTP 密钥失败")
			return
		}
		h.authMu.Lock()
		h.pendingTOTPSecret = sec
		account := h.accountName
		h.authMu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"secret":      sec,
			"otpauth_uri": BuildTOTPAuthURI("PlumeDesk", account, sec),
			"issuer":      "PlumeDesk",
			"account":     account,
		})
	}))

	mux.HandleFunc("/api/account/totp/confirm", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, true); !ok {
			return
		}
		var req struct {
			Code string `json:"code"`
		}
		if !decodeJSONBody(w, r, &req) {
			return
		}
		ip := resolveClientIP(r, h.trustedProxies)
		now := time.Now()
		if h.cfg.RateLimiter != nil {
			if ok, retry := h.cfg.RateLimiter.Allow(ip, now); !ok {
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				h.cfg.Audit.Log(AuditEvent{Event: "auth_banned", IP: ip, Role: protoRoleClientLabel, Detail: fmt.Sprintf("api_totp_confirm retry_after=%ds", secs)})
				writeAPIErr(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("尝试次数过多，请 %d 秒后再试", secs))
				return
			}
		}
		if ok, retry := h.totpLimiter.Allow("__global_totp__", now); !ok {
			secs := int(retry.Seconds())
			if secs < 1 {
				secs = 1
			}
			writeAPIErr(w, http.StatusTooManyRequests, "totp_rate_limited", fmt.Sprintf("全局动态验证码错误次数过多，请 %d 秒后再试", secs))
			return
		}

		h.authMu.RLock()
		pending := h.pendingTOTPSecret
		h.authMu.RUnlock()
		if pending == "" {
			writeAPIErr(w, http.StatusBadRequest, "no_pending_totp", "请先生成二次验证二维码")
			return
		}
		if !VerifyTOTP(pending, req.Code, time.Now()) {
			if h.cfg.RateLimiter != nil {
				_, _ = h.cfg.RateLimiter.RecordFailure(ip, time.Now())
			}
			_, _ = h.totpLimiter.RecordFailure("__global_totp__", time.Now())
			h.cfg.Audit.Log(AuditEvent{Event: "auth_fail", IP: ip, Role: protoRoleClientLabel, Detail: "api_totp_confirm_bad_code"})
			writeAPIErr(w, http.StatusBadRequest, "bad_totp", "验证码不正确，请核对手机时间并重试")
			return
		}
		plainCodes, codeHashes, err := GenerateRecoveryCodes(8)
		if err != nil {
			writeAPIErr(w, http.StatusInternalServerError, "recovery_error", "生成恢复码失败")
			return
		}

		h.authMu.Lock()
		if h.pendingTOTPSecret != pending {
			h.authMu.Unlock()
			writeAPIErr(w, http.StatusConflict, "totp_pending_changed", "二次验证配置已变更，请重试")
			return
		}
		prevSecret := h.totpSecret
		prevHashes := h.totpRecoveryHashes
		h.totpSecret = pending
		h.pendingTOTPSecret = ""
		h.totpRecoveryHashes = codeHashes
		h.authMu.Unlock()

		hashesCopy := append([]string(nil), codeHashes...)
		if err := h.persistConfig(func(fc *FileConfig) {
			fc.TOTPSecret = pending
			fc.TOTPRecoveryHashes = hashesCopy
		}); err != nil {
			h.authMu.Lock()
			h.totpSecret = prevSecret
			h.pendingTOTPSecret = pending
			h.totpRecoveryHashes = prevHashes
			h.authMu.Unlock()
			writeAPIErr(w, http.StatusInternalServerError, "persist_failed", "保存二次验证配置失败")
			return
		}

		if h.cfg.RateLimiter != nil {
			h.cfg.RateLimiter.RecordSuccess(ip)
		}
		h.totpLimiter.RecordSuccess("__global_totp__")
		h.cfg.Audit.Log(AuditEvent{Event: "totp_enabled", IP: ip, Role: protoRoleClientLabel})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"totp_enabled":   true,
			"recovery_codes": plainCodes,
		})
	}))

	mux.HandleFunc("/api/account/totp/disable", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, true); !ok {
			return
		}
		var req struct {
			Password     string `json:"password"`
			Code         string `json:"code"`
			RecoveryCode string `json:"recovery_code"`
		}
		if !decodeJSONBody(w, r, &req) {
			return
		}
		ip := resolveClientIP(r, h.trustedProxies)
		now := time.Now()
		if h.cfg.RateLimiter != nil {
			if ok, retry := h.cfg.RateLimiter.Allow(ip, now); !ok {
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				h.cfg.Audit.Log(AuditEvent{Event: "auth_banned", IP: ip, Role: protoRoleClientLabel, Detail: fmt.Sprintf("api_totp_disable retry_after=%ds", secs)})
				writeAPIErr(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("尝试次数过多，请 %d 秒后再试", secs))
				return
			}
		}

		h.authMu.RLock()
		plainPW, hashPW := h.password, h.passwordHash
		totpSecret := h.totpSecret
		h.authMu.RUnlock()

		if totpSecret != "" {
			if ok, retry := h.totpLimiter.Allow("__global_totp__", now); !ok {
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				writeAPIErr(w, http.StatusTooManyRequests, "totp_rate_limited", fmt.Sprintf("全局动态验证码错误次数过多，请 %d 秒后再试", secs))
				return
			}
		}

		select {
		case h.authSem <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		if h.cfg.RateLimiter != nil {
			if ok, retry := h.cfg.RateLimiter.Allow(ip, time.Now()); !ok {
				<-h.authSem
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				h.cfg.Audit.Log(AuditEvent{Event: "auth_banned", IP: ip, Role: protoRoleClientLabel, Detail: fmt.Sprintf("api_totp_disable retry_after=%ds", secs)})
				writeAPIErr(w, http.StatusTooManyRequests, "rate_limited", fmt.Sprintf("尝试次数过多，请 %d 秒后再试", secs))
				return
			}
		}
		pwOK := VerifyPassword(plainPW, hashPW, req.Password)
		<-h.authSem
		if !pwOK {
			if h.cfg.RateLimiter != nil {
				_, _ = h.cfg.RateLimiter.RecordFailure(ip, time.Now())
			}
			h.cfg.Audit.Log(AuditEvent{Event: "auth_fail", IP: ip, Role: protoRoleClientLabel, Detail: "api_totp_disable_bad_password"})
			writeAPIErr(w, http.StatusUnauthorized, "bad_password", "密码错误")
			return
		}

		h.authMu.Lock()
		prevSecret := h.totpSecret
		prevPending := h.pendingTOTPSecret
		prevHashes := h.totpRecoveryHashes
		if prevSecret != "" {
			_, _, ok := h.verifySecondFactorLocked(prevSecret, prevHashes, req.Code, req.RecoveryCode)
			if !ok {
				h.authMu.Unlock()
				if h.cfg.RateLimiter != nil {
					_, _ = h.cfg.RateLimiter.RecordFailure(ip, time.Now())
				}
				_, _ = h.totpLimiter.RecordFailure("__global_totp__", time.Now())
				h.cfg.Audit.Log(AuditEvent{Event: "auth_fail", IP: ip, Role: protoRoleClientLabel, Detail: "api_totp_disable_bad_totp"})
				writeAPIErr(w, http.StatusUnauthorized, "bad_totp", "动态验证码或恢复码错误")
				return
			}
		}
		h.totpSecret = ""
		h.pendingTOTPSecret = ""
		h.totpRecoveryHashes = nil
		h.authMu.Unlock()

		if err := h.persistConfig(func(fc *FileConfig) {
			fc.TOTPSecret = ""
			fc.TOTPRecoveryHashes = nil
		}); err != nil {
			h.authMu.Lock()
			h.totpSecret = prevSecret
			h.pendingTOTPSecret = prevPending
			h.totpRecoveryHashes = prevHashes
			h.authMu.Unlock()
			writeAPIErr(w, http.StatusInternalServerError, "persist_failed", "保存二次验证配置失败")
			return
		}

		if h.cfg.RateLimiter != nil {
			h.cfg.RateLimiter.RecordSuccess(ip)
		}
		if prevSecret != "" {
			h.totpLimiter.RecordSuccess("__global_totp__")
		}
		h.cfg.Audit.Log(AuditEvent{Event: "totp_disabled", IP: ip, Role: protoRoleClientLabel})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           true,
			"totp_enabled": false,
		})
	}))

	mux.HandleFunc("/api/account/host-token/rotate", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, true); !ok {
			return
		}
		newTok, err := GenerateRandomPassword(24)
		if err != nil {
			writeAPIErr(w, http.StatusInternalServerError, "token_error", "生成被控端凭证失败")
			return
		}
		h.authMu.Lock()
		prevTok, prevHash := h.hostToken, h.hostTokenHash
		h.hostToken = newTok
		h.hostTokenHash = ""
		h.authMu.Unlock()

		if err := h.persistConfig(func(fc *FileConfig) {
			fc.HostToken = newTok
			fc.HostTokenHash = ""
		}); err != nil {
			h.authMu.Lock()
			h.hostToken = prevTok
			h.hostTokenHash = prevHash
			h.authMu.Unlock()
			writeAPIErr(w, http.StatusInternalServerError, "persist_failed", "保存被控端凭证失败")
			return
		}

		ip := resolveClientIP(r, h.trustedProxies)
		h.cfg.Audit.Log(AuditEvent{Event: "host_token_rotated", IP: ip, Role: protoRoleClientLabel})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"host_token": newTok,
		})
	}))

	mux.HandleFunc("/api/server/settings", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, true); !ok {
			return
		}
		var req struct {
			ServerName   *string `json:"server_name"`
			AccountName  *string `json:"account_name"`
			TURNPublicIP *string `json:"turn_public_ip"`
		}
		if !decodeJSONBody(w, r, &req) {
			return
		}

		h.authMu.Lock()
		prevServerName := h.serverName
		prevAccountName := h.accountName
		prevTurnIP := h.turnIP
		newServerName := h.serverName
		newAccountName := h.accountName
		newTurnIP := h.turnIP
		if req.ServerName != nil {
			if s := sanitizeLabel(*req.ServerName, 64); s != "" {
				newServerName = s
			}
		}
		if req.AccountName != nil {
			if s := sanitizeLabel(*req.AccountName, 32); s != "" {
				newAccountName = s
			}
		}
		if req.TURNPublicIP != nil {
			trimmed := strings.TrimSpace(*req.TURNPublicIP)
			if trimmed != "" {
				parsed := net.ParseIP(trimmed)
				if parsed == nil || parsed.To4() == nil {
					h.authMu.Unlock()
					writeAPIErr(w, http.StatusBadRequest, "bad_turn_ip", "TURN 公网 IP 必须为有效的 IPv4 地址")
					return
				}
			}
			newTurnIP = trimmed
		}
		h.serverName = newServerName
		h.accountName = newAccountName
		h.turnIP = newTurnIP
		h.authMu.Unlock()

		if opts.OnTURNUpdate != nil && newTurnIP != prevTurnIP {
			if err := opts.OnTURNUpdate(newTurnIP); err != nil {
				h.authMu.Lock()
				if errors.Is(err, ErrTURNReloadRollbackFailed) {
					h.turnIP = ""
				} else {
					h.turnIP = prevTurnIP
				}
				h.authMu.Unlock()
				writeAPIErr(w, http.StatusInternalServerError, "turn_reload_failed", "热更新 TURN 服务失败: "+err.Error())
				return
			}
		}

		if err := h.persistConfig(func(fc *FileConfig) {
			fc.ServerName = newServerName
			fc.AccountName = newAccountName
			fc.TURNPublicIP = newTurnIP
		}); err != nil {
			h.authMu.Lock()
			h.serverName = prevServerName
			h.accountName = prevAccountName
			h.turnIP = prevTurnIP
			h.authMu.Unlock()
			writeAPIErr(w, http.StatusInternalServerError, "persist_failed", "保存服务端设置失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"server_name":    newServerName,
			"account_name":   newAccountName,
			"turn_public_ip": newTurnIP,
			"turn_enabled":   newTurnIP != "",
		})
	}))

	mux.HandleFunc("/api/devices/meta", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, true); !ok {
			return
		}
		var req struct {
			DeviceID   string `json:"device_id"`
			MACAddress string `json:"mac_address"`
			DeviceName string `json:"device_name"`
			Note       string `json:"note"`
			Group      string `json:"group"`
		}
		if !decodeJSONBody(w, r, &req) {
			return
		}
		if !h.UpdateDeviceMeta(req.DeviceID, req.MACAddress, req.DeviceName, req.Note, req.Group) {
			writeAPIErr(w, http.StatusNotFound, "device_not_found", "未找到对应设备")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("/api/devices", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, true); !ok {
			return
		}
		var req struct {
			DeviceID   string `json:"device_id"`
			MACAddress string `json:"mac_address"`
			DeviceName string `json:"device_name"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if !decodeJSONBody(w, r, &req) {
				return
			}
		} else {
			req.DeviceID = r.URL.Query().Get("device_id")
			req.MACAddress = r.URL.Query().Get("mac_address")
			req.DeviceName = r.URL.Query().Get("device_name")
		}
		deleted, online := h.DeleteOfflineDevice(req.DeviceID, req.MACAddress, req.DeviceName)
		if online {
			writeAPIErr(w, http.StatusConflict, "device_online", "在线设备不可移除，请先停止被控端")
			return
		}
		if !deleted {
			writeAPIErr(w, http.StatusNotFound, "device_not_found", "未找到对应离线设备")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("/api/server/update/status", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, true); !ok {
			return
		}
		writeJSON(w, http.StatusOK, h.snapshotUpdateStatus())
	}))

	mux.HandleFunc("/api/server/update/check", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, true); !ok {
			return
		}
		var req serverUpdateRequest
		if r.Body != nil && r.ContentLength != 0 {
			if !decodeJSONBody(w, r, &req) {
				return
			}
		}
		opts, errCode, errMsg := h.buildUpdateOptions(r.Context(), req, true, nil)
		if errCode != "" {
			writeAPIErr(w, http.StatusBadRequest, errCode, errMsg)
			return
		}
		res, err := RunSelfUpdate(opts)
		if err != nil {
			writeAPIErr(w, http.StatusBadGateway, "update_check_failed", err.Error())
			return
		}
		inDocker := IsRunningInDocker()
		canAutoRestart := CachedSystemdServiceActive("plume-server")
		nowUnix := time.Now().Unix()
		h.updateMu.Lock()
		if h.updateStatus.State == "running" || h.updateStatus.State == "restarting" {
			st := serverUpdateStatus{
				State:          h.updateStatus.State,
				Percent:        h.updateStatus.Percent,
				CurrentVersion: res.CurrentVersion,
				LatestVersion:  res.LatestVersion,
				Channel:        res.Channel,
				UsedMirror:     res.UsedMirror,
				HasUpdate:      res.HasUpdate,
				Notes:          res.Notes,
				Message:        res.Message,
				InDocker:       inDocker,
				CanAutoRestart: canAutoRestart,
				GOOS:           runtime.GOOS,
				GOARCH:         runtime.GOARCH,
				UpdatedAt:      nowUnix,
			}
			h.updateMu.Unlock()
			writeJSON(w, http.StatusOK, st)
			return
		}
		h.updateStatus.CurrentVersion = res.CurrentVersion
		h.updateStatus.LatestVersion = res.LatestVersion
		h.updateStatus.Channel = res.Channel
		h.updateStatus.UsedMirror = res.UsedMirror
		h.updateStatus.HasUpdate = res.HasUpdate
		h.updateStatus.Notes = res.Notes
		h.updateStatus.Message = res.Message
		h.updateStatus.InDocker = inDocker
		h.updateStatus.CanAutoRestart = canAutoRestart
		h.updateStatus.UpdatedAt = nowUnix
		st := h.updateStatus
		h.updateMu.Unlock()
		writeJSON(w, http.StatusOK, st)
	}))

	mux.HandleFunc("/api/server/update/apply", h.withAPICORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeAPIErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if _, ok := h.requireAuth(w, r, true); !ok {
			return
		}
		var req serverUpdateRequest
		if r.Body != nil && r.ContentLength != 0 {
			if !decodeJSONBody(w, r, &req) {
				return
			}
		}
		if _, errCode, errMsg := h.buildUpdateOptions(context.Background(), req, false, nil); errCode != "" {
			writeAPIErr(w, http.StatusBadRequest, errCode, errMsg)
			return
		}
		inDocker := IsRunningInDocker()
		canAutoRestart := CachedSystemdServiceActive("plume-server")
		h.updateMu.Lock()
		if h.updateStatus.State == "running" || h.updateStatus.State == "restarting" {
			h.updateMu.Unlock()
			writeAPIErr(w, http.StatusConflict, "update_in_progress", "服务端正在执行更新，请稍候")
			return
		}
		h.updateStatus = serverUpdateStatus{
			State:          "running",
			Percent:        2,
			CurrentVersion: h.version,
			Channel:        firstNonEmpty(req.Channel, "stable"),
			Message:        "正在初始化服务端更新任务...",
			Logs:           []string{},
			InDocker:       inDocker,
			CanAutoRestart: canAutoRestart,
			GOOS:           runtime.GOOS,
			GOARCH:         runtime.GOARCH,
			UpdatedAt:      time.Now().Unix(),
		}
		stCopy := h.updateStatus
		h.updateMu.Unlock()

		go h.runAsyncServerUpdate(req)
		writeJSON(w, http.StatusAccepted, stCopy)
	}))
}

type serverUpdateStatus struct {
	State          string   `json:"state"` // "idle" | "running" | "restarting" | "done" | "error"
	Percent        int      `json:"percent"`
	CurrentVersion string   `json:"current_version"`
	LatestVersion  string   `json:"latest_version,omitempty"`
	Channel        string   `json:"channel,omitempty"`
	UsedMirror     string   `json:"used_mirror,omitempty"`
	HasUpdate      bool     `json:"has_update"`
	Notes          string   `json:"notes,omitempty"`
	Message        string   `json:"message,omitempty"`
	Logs           []string `json:"logs,omitempty"`
	InDocker       bool     `json:"in_docker"`
	CanAutoRestart bool     `json:"can_auto_restart"`
	GOOS           string   `json:"goos"`
	GOARCH         string   `json:"goarch"`
	UpdatedAt      int64    `json:"updated_at"`
}

type serverUpdateRequest struct {
	Repo         string `json:"repo"`
	Channel      string `json:"channel"`
	CNAccel      *bool  `json:"cn_accel"`
	CustomMirror string `json:"custom_mirror"`
	Force        bool   `json:"force"`
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}

func (h *Hub) snapshotUpdateStatus() serverUpdateStatus {
	inDocker := IsRunningInDocker()
	canAutoRestart := CachedSystemdServiceActive("plume-server")
	h.updateMu.Lock()
	defer h.updateMu.Unlock()
	st := h.updateStatus
	if st.CurrentVersion == "" {
		st.CurrentVersion = h.version
	}
	st.InDocker = inDocker
	st.CanAutoRestart = canAutoRestart
	st.GOOS = runtime.GOOS
	st.GOARCH = runtime.GOARCH
	if len(st.Logs) > 0 {
		st.Logs = append([]string(nil), st.Logs...)
	}
	return st
}

func (h *Hub) buildUpdateOptions(ctx context.Context, req serverUpdateRequest, checkOnly bool, out *updateLogWriter) (UpdateOptions, string, string) {
	configuredRepo := strings.TrimSpace(os.Getenv("PLUME_UPDATE_REPO"))
	if configuredRepo == "" {
		configuredRepo = DefaultUpdateRepo
	}
	if reqRepo := strings.TrimSpace(req.Repo); reqRepo != "" && reqRepo != configuredRepo {
		return UpdateOptions{}, "invalid_repo", "不允许指定与服务端配置不一致的更新仓库"
	}
	customMirror := strings.TrimSpace(req.CustomMirror)
	if customMirror != "" {
		if _, err := normalizeMirrorPrefix(customMirror); err != nil {
			return UpdateOptions{}, "invalid_mirror", err.Error()
		}
	}
	channel := strings.TrimSpace(req.Channel)
	if channel == "" {
		channel = "stable"
	}
	cnAccel := true
	if req.CNAccel != nil {
		cnAccel = *req.CNAccel
	}
	opts := UpdateOptions{
		Repo:           configuredRepo,
		Channel:        channel,
		CNAccel:        cnAccel,
		CustomMirror:   customMirror,
		CurrentVersion: h.version,
		CheckOnly:      checkOnly,
		Force:          req.Force,
		ServiceName:    "plume-server",
		NoRestart:      true,
		Context:        ctx,
	}
	if out != nil {
		opts.Out = out
	}
	return opts, "", ""
}

type updateLogWriter struct {
	hub *Hub
	buf string
}

func (w *updateLogWriter) Write(p []byte) (int, error) {
	w.buf += string(p)
	for {
		idx := strings.IndexByte(w.buf, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimSpace(w.buf[:idx])
		w.buf = w.buf[idx+1:]
		if line != "" {
			w.hub.recordUpdateLog(line)
		}
	}
	return len(p), nil
}

func (h *Hub) recordUpdateLog(line string) {
	h.updateMu.Lock()
	defer h.updateMu.Unlock()
	h.updateStatus.Logs = append(h.updateStatus.Logs, line)
	if len(h.updateStatus.Logs) > 80 {
		h.updateStatus.Logs = h.updateStatus.Logs[len(h.updateStatus.Logs)-80:]
	}
	h.updateStatus.Message = strings.TrimPrefix(line, "[update] ")
	h.updateStatus.UpdatedAt = time.Now().Unix()

	if strings.Contains(line, "正在获取更新清单") {
		if h.updateStatus.Percent < 8 {
			h.updateStatus.Percent = 8
		}
	} else if strings.Contains(line, "正在下载更新包") {
		if h.updateStatus.Percent < 15 {
			h.updateStatus.Percent = 15
		}
	} else if idx := strings.Index(line, "下载进度:"); idx >= 0 {
		rest := strings.TrimSpace(line[idx+len("下载进度:"):])
		rest = strings.TrimSuffix(rest, "%")
		if pct, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
			mapped := 15 + (pct*75)/100
			if mapped > h.updateStatus.Percent && mapped <= 92 {
				h.updateStatus.Percent = mapped
			}
		}
	} else if strings.Contains(line, "SHA-256 校验通过") {
		if h.updateStatus.Percent < 94 {
			h.updateStatus.Percent = 94
		}
	} else if strings.Contains(line, "已成功更新至版本") {
		if h.updateStatus.Percent < 96 {
			h.updateStatus.Percent = 96
		}
	}
}

func (h *Hub) runAsyncServerUpdate(req serverUpdateRequest) {
	lw := &updateLogWriter{hub: h}
	opts, errCode, errMsg := h.buildUpdateOptions(context.Background(), req, false, lw)
	if errCode != "" {
		h.updateMu.Lock()
		h.updateStatus.State = "error"
		h.updateStatus.Message = errMsg
		h.updateStatus.Logs = append(h.updateStatus.Logs, "[update] 错误: "+errMsg)
		h.updateStatus.UpdatedAt = time.Now().Unix()
		h.updateMu.Unlock()
		return
	}
	res, err := RunSelfUpdate(opts)
	if err != nil {
		h.updateMu.Lock()
		h.updateStatus.State = "error"
		h.updateStatus.Message = err.Error()
		h.updateStatus.Logs = append(h.updateStatus.Logs, "[update] 错误: "+err.Error())
		h.updateStatus.UpdatedAt = time.Now().Unix()
		h.updateMu.Unlock()
		return
	}

	if !res.Updated {
		h.updateMu.Lock()
		h.updateStatus.State = "done"
		h.updateStatus.Percent = 100
		h.updateStatus.LatestVersion = res.LatestVersion
		h.updateStatus.UsedMirror = res.UsedMirror
		h.updateStatus.HasUpdate = res.HasUpdate
		h.updateStatus.Notes = res.Notes
		h.updateStatus.Message = res.Message
		h.updateStatus.UpdatedAt = time.Now().Unix()
		h.updateMu.Unlock()
		return
	}

	canRestart := CachedSystemdServiceActive("plume-server")
	inDocker := IsRunningInDocker()
	if canRestart {
		h.updateMu.Lock()
		h.updateStatus.State = "restarting"
		h.updateStatus.Percent = 98
		h.updateStatus.LatestVersion = res.LatestVersion
		h.updateStatus.UsedMirror = res.UsedMirror
		h.updateStatus.HasUpdate = false
		h.updateStatus.Notes = res.Notes
		h.updateStatus.Message = "新版本已替换，正在重启服务端..."
		h.updateStatus.CanAutoRestart = true
		h.updateStatus.UpdatedAt = time.Now().Unix()
		h.updateMu.Unlock()

		// Delay slightly so polling clients receive the "restarting" status before systemd stops us.
		time.Sleep(1500 * time.Millisecond)
		if !RestartService("plume-server", lw) {
			h.updateMu.Lock()
			h.updateStatus.State = "done"
			h.updateStatus.Percent = 100
			h.updateStatus.Message = "二进制已替换，但自动重启服务失败，请手动重启 plume-server"
			h.updateStatus.UpdatedAt = time.Now().Unix()
			h.updateMu.Unlock()
		}
		return
	}

	msg := fmt.Sprintf("已更新至 %s，请重启服务端进程使新版本生效", res.LatestVersion)
	if inDocker {
		msg = fmt.Sprintf("已更新至 %s（Docker 容器环境，请执行 docker restart 使新版本生效）", res.LatestVersion)
	}
	h.updateMu.Lock()
	h.updateStatus.State = "done"
	h.updateStatus.Percent = 100
	h.updateStatus.LatestVersion = res.LatestVersion
	h.updateStatus.UsedMirror = res.UsedMirror
	h.updateStatus.HasUpdate = false
	h.updateStatus.Notes = res.Notes
	h.updateStatus.InDocker = inDocker
	h.updateStatus.CanAutoRestart = false
	h.updateStatus.Message = msg
	h.updateStatus.UpdatedAt = time.Now().Unix()
	h.updateMu.Unlock()
}

const protoRoleClientLabel = "client"
