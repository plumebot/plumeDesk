package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"plumedesk/proto"
)

func apiDo(t *testing.T, ts *httptest.Server, method, path, token string, body any) (int, map[string]any, http.Header) {
	t.Helper()
	var buf *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		buf = bytes.NewReader(raw)
	} else {
		buf = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, ts.URL+path, buf)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out := make(map[string]any)
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out, resp.Header.Clone()
}

func TestEnsureZeroConfigAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	cfg, created, err := EnsureZeroConfig(cfgPath)
	if err != nil {
		t.Fatalf("EnsureZeroConfig first: %v", err)
	}
	if !created {
		t.Fatalf("expected created=true on first init")
	}
	if !cfg.MustChangePassword {
		t.Fatalf("expected must_change_password=true")
	}
	if cfg.Password != "" {
		t.Fatalf("default password must not be stored in plaintext")
	}
	if !VerifyPassword("", cfg.PasswordHash, DefaultInitialPassword) {
		t.Fatalf("expected default password hash to verify %q", DefaultInitialPassword)
	}
	if cfg.SessionSecret == "" || cfg.TURNSecret == "" || cfg.HostToken == "" {
		t.Fatalf("expected auto-generated secrets, got %+v", cfg)
	}
	raw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw), DefaultInitialPassword) {
		t.Fatalf("config file must not contain plaintext default password")
	}

	cfg2, created2, err := EnsureZeroConfig(cfgPath)
	if err != nil {
		t.Fatalf("EnsureZeroConfig second: %v", err)
	}
	if created2 {
		t.Fatalf("expected created=false on second load")
	}
	if cfg2.SessionSecret != cfg.SessionSecret || cfg2.HostToken != cfg.HostToken || cfg2.TURNSecret != cfg.TURNSecret {
		t.Fatalf("expected idempotent secrets across reloads")
	}
}

func TestZeroConfigOnboardingPassword2FAAndDeviceMeta(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	fileCfg, _, err := EnsureZeroConfig(cfgPath)
	if err != nil {
		t.Fatalf("EnsureZeroConfig: %v", err)
	}

	var saveMu sync.Mutex
	onCfgChange := func(mutator func(*FileConfig)) {
		saveMu.Lock()
		defer saveMu.Unlock()
		mutator(&fileCfg)
		if serr := SaveFileConfig(cfgPath, fileCfg); serr != nil {
			t.Errorf("SaveFileConfig: %v", serr)
		}
	}
	onDevicesChange := func(devs []KnownDevice) {
		onCfgChange(func(fc *FileConfig) { fc.Devices = devs })
	}

	hub := NewHub(Config{
		ServerName:         fileCfg.ServerName,
		AccountName:        fileCfg.AccountName,
		Version:            "1.0.0-test",
		TLSMode:            "off",
		PasswordHash:       fileCfg.PasswordHash,
		MustChangePassword: fileCfg.MustChangePassword,
		SessionSecret:      fileCfg.SessionSecret,
		HostToken:          fileCfg.HostToken,
		TURNSecret:         fileCfg.TURNSecret,
		TURNPort:           fileCfg.TURNPort,
		RateLimiter:        NewLoginRateLimiter(5, time.Minute),
		KnownDevices: []KnownDevice{
			{DeviceID: "off_1", DeviceName: "StudyPC", MACAddress: "AA:BB:CC:DD:EE:01", LastSeen: 1700000000},
		},
		OnDevicesChange: onDevicesChange,
		OnConfigChange:  onCfgChange,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", hub.ServeWS)
	hub.RegisterAPI(mux, APIOptions{})
	ts := httptest.NewServer(SecurityHeadersMiddleware(mux))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"

	// 1. Check /api/server-info
	st, info, _ := apiDo(t, ts, http.MethodGet, "/api/server-info", "", nil)
	if st != http.StatusOK || info["must_change_password"] != true || info["totp_required"] != false || info["version"] != "1.0.0-test" {
		t.Fatalf("unexpected server-info: %d %+v", st, info)
	}

	// 2. CORS preflight
	req, _ := http.NewRequest(http.MethodOptions, ts.URL+"/api/auth/login", nil)
	req.Header.Set("Origin", "http://wails.localhost")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusNoContent || resp.Header.Get("Access-Control-Allow-Origin") != "http://wails.localhost" {
		t.Fatalf("CORS preflight failed: err=%v status=%v hdr=%v", err, resp, resp.Header)
	}
	_ = resp.Body.Close()

	// 3. Login with default password -> onboarding token
	st, loginResp, _ := apiDo(t, ts, http.MethodPost, "/api/auth/login", "", map[string]any{"password": DefaultInitialPassword})
	if st != http.StatusOK || loginResp["scope"] != "onboarding" || loginResp["must_change_password"] != true {
		t.Fatalf("expected onboarding login, got %d %+v", st, loginResp)
	}
	onboardTok, _ := loginResp["token"].(string)

	// 4. Verify onboarding cannot access full endpoints or /ws
	if st, _, _ := apiDo(t, ts, http.MethodPost, "/api/account/totp/prepare", onboardTok, nil); st != http.StatusForbidden {
		t.Fatalf("expected onboarding token forbidden on totp/prepare, got %d", st)
	}
	cBlock, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	_ = cBlock.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: onboardTok, Role: proto.RoleClient})
	var wsErr proto.SignalMsg
	if err := cBlock.ReadJSON(&wsErr); err != nil || wsErr.Type != proto.MsgAuthErr || wsErr.Code != "must_change_password" {
		t.Fatalf("expected ws must_change_password block, got err=%v msg=%+v", err, wsErr)
	}
	_ = cBlock.Close()

	// Also password login on /ws blocked while must_change_password=true
	cBlockPW, _, _ := websocket.DefaultDialer.Dial(wsURL, nil)
	_ = cBlockPW.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: DefaultInitialPassword, Role: proto.RoleClient})
	var wsErrPW proto.SignalMsg
	if err := cBlockPW.ReadJSON(&wsErrPW); err != nil || wsErrPW.Type != proto.MsgAuthErr || wsErrPW.Code != "must_change_password" {
		t.Fatalf("expected ws password block while onboarding, got err=%v msg=%+v", err, wsErrPW)
	}
	_ = cBlockPW.Close()

	// 5. Reject weak / default new passwords
	if st, _, _ := apiDo(t, ts, http.MethodPost, "/api/account/change-password", onboardTok, map[string]any{
		"current_password": DefaultInitialPassword, "new_password": "short",
	}); st != http.StatusBadRequest {
		t.Fatalf("expected short password rejected, got %d", st)
	}
	if st, _, _ := apiDo(t, ts, http.MethodPost, "/api/account/change-password", onboardTok, map[string]any{
		"current_password": DefaultInitialPassword, "new_password": DefaultInitialPassword,
	}); st != http.StatusBadRequest {
		t.Fatalf("expected default password rejected, got %d", st)
	}

	// 6. Change password -> full token + old onboarding token invalidated
	newPW := "StrongPass!2026"
	st, chResp, _ := apiDo(t, ts, http.MethodPost, "/api/account/change-password", onboardTok, map[string]any{
		"current_password": DefaultInitialPassword, "new_password": newPW,
	})
	if st != http.StatusOK || chResp["scope"] != "full" || chResp["must_change_password"] != false {
		t.Fatalf("change-password failed: %d %+v", st, chResp)
	}
	fullTok, _ := chResp["token"].(string)
	if st, _, _ := apiDo(t, ts, http.MethodGet, "/api/account/profile", onboardTok, nil); st != http.StatusUnauthorized {
		t.Fatalf("expected old onboarding token invalidated, got %d", st)
	}

	// Full token connects to /ws cleanly (including wails.localhost Origin)
	cOK, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": []string{"http://wails.localhost"}})
	if err != nil {
		t.Fatalf("dial ws with full token & wails origin: %v", err)
	}
	_ = cOK.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: fullTok, Role: proto.RoleClient})
	var wsOK proto.SignalMsg
	if err := cOK.ReadJSON(&wsOK); err != nil || wsOK.Type != proto.MsgAuthOK {
		t.Fatalf("expected ws auth_ok with full token, got err=%v msg=%+v", err, wsOK)
	}
	_ = cOK.Close()

	// 7. 2FA prepare -> not enabled yet -> bad confirm fails -> valid confirm enables + returns 8 recovery codes
	st, prep, _ := apiDo(t, ts, http.MethodPost, "/api/account/totp/prepare", fullTok, nil)
	if st != http.StatusOK || !strings.HasPrefix(prep["otpauth_uri"].(string), "otpauth://totp/") {
		t.Fatalf("totp prepare failed: %d %+v", st, prep)
	}
	secret := prep["secret"].(string)
	if hub.TOTPRequired() {
		t.Fatalf("totp must not be enabled before confirm")
	}
	if st, _, _ := apiDo(t, ts, http.MethodPost, "/api/account/totp/confirm", fullTok, map[string]any{"code": "000000"}); st != http.StatusBadRequest {
		t.Fatalf("expected bad totp confirm rejected, got %d", st)
	}
	validCode, _ := ComputeTOTP(secret, time.Now())
	st, conf, _ := apiDo(t, ts, http.MethodPost, "/api/account/totp/confirm", fullTok, map[string]any{"code": validCode})
	if st != http.StatusOK || conf["totp_enabled"] != true {
		t.Fatalf("totp confirm failed: %d %+v", st, conf)
	}
	rawCodes, _ := conf["recovery_codes"].([]any)
	if len(rawCodes) != 8 {
		t.Fatalf("expected 8 recovery codes, got %d", len(rawCodes))
	}
	recCode := rawCodes[0].(string)

	// Login without TOTP fails
	if st, _, _ := apiDo(t, ts, http.MethodPost, "/api/auth/login", "", map[string]any{"password": newPW}); st != http.StatusUnauthorized {
		t.Fatalf("expected login without totp rejected, got %d", st)
	}
	// Login with one-time recovery code succeeds once, fails on replay
	if st, _, _ := apiDo(t, ts, http.MethodPost, "/api/auth/login", "", map[string]any{"password": newPW, "recovery_code": recCode}); st != http.StatusOK {
		t.Fatalf("expected login with recovery code to succeed, got %d", st)
	}
	if st, _, _ := apiDo(t, ts, http.MethodPost, "/api/auth/login", "", map[string]any{"password": newPW, "recovery_code": recCode}); st != http.StatusUnauthorized {
		t.Fatalf("expected replayed recovery code to fail, got %d", st)
	}
	// Disable 2FA using another recovery code
	recCode2 := rawCodes[1].(string)
	if st, _, _ := apiDo(t, ts, http.MethodPost, "/api/account/totp/disable", fullTok, map[string]any{"password": newPW, "recovery_code": recCode2}); st != http.StatusOK {
		t.Fatalf("expected totp disable to succeed, got %d", st)
	}
	if hub.TOTPRequired() {
		t.Fatalf("expected totp disabled")
	}

	// 8. Host token rotate & server settings update
	oldHT := fileCfg.HostToken
	st, rot, _ := apiDo(t, ts, http.MethodPost, "/api/account/host-token/rotate", fullTok, nil)
	if st != http.StatusOK || rot["host_token"] == "" || rot["host_token"] == oldHT {
		t.Fatalf("host-token rotate failed: %d %+v", st, rot)
	}
	st, setResp, _ := apiDo(t, ts, http.MethodPut, "/api/server/settings", fullTok, map[string]any{
		"server_name":  "Home-NAS",
		"account_name": "owner",
	})
	if st != http.StatusOK || setResp["server_name"] != "Home-NAS" || setResp["account_name"] != "owner" {
		t.Fatalf("server settings update failed: %d %+v", st, setResp)
	}

	// 9. Device meta update & delete offline device
	if st, _, _ := apiDo(t, ts, http.MethodPut, "/api/devices/meta", fullTok, map[string]any{
		"device_id": "off_1", "note": "书房主力", "group": "办公",
	}); st != http.StatusOK {
		t.Fatalf("device meta update failed: %d", st)
	}
	devs := hub.snapshotDevices()
	if len(devs) != 1 || devs[0].Note != "书房主力" || devs[0].Group != "办公" {
		t.Fatalf("expected updated note/group, got %+v", devs)
	}
	if st, _, _ := apiDo(t, ts, http.MethodDelete, "/api/devices", fullTok, map[string]any{"device_id": "off_1"}); st != http.StatusOK {
		t.Fatalf("delete offline device failed: %d", st)
	}
	if len(hub.snapshotDevices()) != 0 {
		t.Fatalf("expected offline device deleted")
	}

	// Wait briefly for async persistence then verify saved config
	time.Sleep(150 * time.Millisecond)
	saved, err := LoadFileConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadFileConfig saved: %v", err)
	}
	if saved.MustChangePassword || saved.ServerName != "Home-NAS" || saved.TOTPSecret != "" || !VerifyPassword("", saved.PasswordHash, newPW) {
		t.Fatalf("unexpected persisted config: %+v", saved)
	}
}

func TestTokenGenPersistenceAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	fileCfg, _, err := EnsureZeroConfig(cfgPath)
	if err != nil {
		t.Fatalf("EnsureZeroConfig: %v", err)
	}
	var saveMu sync.Mutex
	onCfgChange := func(mutator func(*FileConfig)) {
		saveMu.Lock()
		defer saveMu.Unlock()
		mutator(&fileCfg)
		if serr := SaveFileConfig(cfgPath, fileCfg); serr != nil {
			t.Errorf("SaveFileConfig: %v", serr)
		}
	}

	makeServer := func(fc FileConfig) *httptest.Server {
		h := NewHub(Config{
			PasswordHash:       fc.PasswordHash,
			MustChangePassword: fc.MustChangePassword,
			SessionSecret:      fc.SessionSecret,
			TokenGen:           fc.TokenGen,
			OnConfigChange:     onCfgChange,
		})
		mux := http.NewServeMux()
		h.RegisterAPI(mux, APIOptions{})
		return httptest.NewServer(mux)
	}

	ts1 := makeServer(fileCfg)
	defer ts1.Close()

	_, loginResp, _ := apiDo(t, ts1, http.MethodPost, "/api/auth/login", "", map[string]any{"password": DefaultInitialPassword})
	oldTok, _ := loginResp["token"].(string)
	if oldTok == "" {
		t.Fatalf("expected onboarding token")
	}

	st, chResp, _ := apiDo(t, ts1, http.MethodPost, "/api/account/change-password", oldTok, map[string]any{
		"current_password": DefaultInitialPassword,
		"new_password":     "RestartSafe!2026",
	})
	if st != http.StatusOK {
		t.Fatalf("change-password failed: %d %+v", st, chResp)
	}
	newTok, _ := chResp["token"].(string)

	reloaded, err := LoadFileConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if reloaded.TokenGen <= 1 {
		t.Fatalf("expected persisted token_gen > 1, got %d", reloaded.TokenGen)
	}

	ts2 := makeServer(reloaded)
	defer ts2.Close()

	if st, _, _ := apiDo(t, ts2, http.MethodGet, "/api/account/profile", oldTok, nil); st != http.StatusUnauthorized {
		t.Fatalf("expected old token rejected after restart, got %d", st)
	}
	if st, _, _ := apiDo(t, ts2, http.MethodGet, "/api/account/profile", newTok, nil); st != http.StatusOK {
		t.Fatalf("expected new token valid after restart, got %d", st)
	}
}

func TestServerUpdateEndpointsAuthAndStatus(t *testing.T) {
	pwHash, err := HashPassword("StrongPass!2027")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	hub := NewHub(Config{
		Version:      "0.1.2",
		PasswordHash: pwHash,
	})
	mux := http.NewServeMux()
	hub.RegisterAPI(mux, APIOptions{})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// Unauthenticated requests must be rejected.
	if st, _, _ := apiDo(t, ts, http.MethodGet, "/api/server/update/status", "", nil); st != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauth status, got %d", st)
	}
	if st, _, _ := apiDo(t, ts, http.MethodPost, "/api/server/update/check", "", nil); st != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauth check, got %d", st)
	}
	if st, _, _ := apiDo(t, ts, http.MethodPost, "/api/server/update/apply", "", nil); st != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauth apply, got %d", st)
	}

	st, loginResp, _ := apiDo(t, ts, http.MethodPost, "/api/auth/login", "", map[string]any{"password": "StrongPass!2027"})
	if st != http.StatusOK {
		t.Fatalf("login failed: %d %+v", st, loginResp)
	}
	tok, _ := loginResp["token"].(string)

	st, updResp, _ := apiDo(t, ts, http.MethodGet, "/api/server/update/status", tok, nil)
	if st != http.StatusOK {
		t.Fatalf("update status failed: %d %+v", st, updResp)
	}
	if updResp["current_version"] != "0.1.2" || updResp["state"] != "idle" {
		t.Fatalf("unexpected update status payload: %+v", updResp)
	}

	// Reject arbitrary repo in /check and /apply.
	st, checkErr, _ := apiDo(t, ts, http.MethodPost, "/api/server/update/check", tok, map[string]any{
		"repo": "evil/attacker-repo",
	})
	if st != http.StatusBadRequest || checkErr["code"] != "invalid_repo" {
		t.Fatalf("expected 400 invalid_repo on /check, got %d %+v", st, checkErr)
	}
	st, applyErr, _ := apiDo(t, ts, http.MethodPost, "/api/server/update/apply", tok, map[string]any{
		"repo": "evil/attacker-repo",
	})
	if st != http.StatusBadRequest || applyErr["code"] != "invalid_repo" {
		t.Fatalf("expected 400 invalid_repo on /apply, got %d %+v", st, applyErr)
	}

	// Reject non-HTTPS / credentialed custom_mirror.
	st, mirErr, _ := apiDo(t, ts, http.MethodPost, "/api/server/update/check", tok, map[string]any{
		"custom_mirror": "https://user:pass@mirror.example.com/",
	})
	if st != http.StatusBadRequest || mirErr["code"] != "invalid_mirror" {
		t.Fatalf("expected 400 invalid_mirror on /check, got %d %+v", st, mirErr)
	}
}

func TestAPICORSRejectsThirdPartyOriginAndIPv6TURNIP(t *testing.T) {
	pwHash, err := HashPassword("StrongPass!2027")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	hub := NewHub(Config{
		PasswordHash: pwHash,
		RateLimiter:  NewLoginRateLimiter(5, time.Minute),
	})
	mux := http.NewServeMux()
	hub.RegisterAPI(mux, APIOptions{})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// OPTIONS from third-party Origin must return 403 and no ACAO header.
	reqOpt, _ := http.NewRequest(http.MethodOptions, ts.URL+"/api/auth/login", nil)
	reqOpt.Header.Set("Origin", "https://evil.example.com")
	respOpt, err := http.DefaultClient.Do(reqOpt)
	if err != nil {
		t.Fatalf("options req: %v", err)
	}
	_ = respOpt.Body.Close()
	if respOpt.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for evil OPTIONS Origin, got %d", respOpt.StatusCode)
	}
	if got := respOpt.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO header for evil Origin, got %q", got)
	}

	// GET from third-party Origin must NOT reflect ACAO header.
	reqGet, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/server-info", nil)
	reqGet.Header.Set("Origin", "https://evil.example.com")
	respGet, err := http.DefaultClient.Do(reqGet)
	if err != nil {
		t.Fatalf("get req: %v", err)
	}
	_ = respGet.Body.Close()
	if got := respGet.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO header for evil GET Origin, got %q", got)
	}

	// IPv6 TURNPublicIP must be rejected by /api/server/settings.
	st, loginResp, _ := apiDo(t, ts, http.MethodPost, "/api/auth/login", "", map[string]any{"password": "StrongPass!2027"})
	if st != http.StatusOK {
		t.Fatalf("login failed: %d %+v", st, loginResp)
	}
	tok, _ := loginResp["token"].(string)
	st, setErr, _ := apiDo(t, ts, http.MethodPut, "/api/server/settings", tok, map[string]any{
		"turn_public_ip": "2001:db8::1",
	})
	if st != http.StatusBadRequest || setErr["code"] != "bad_turn_ip" {
		t.Fatalf("expected 400 bad_turn_ip for IPv6 turn_public_ip, got %d %+v", st, setErr)
	}
}

func TestConcurrentRecoveryCodeNoReplay(t *testing.T) {
	pw := "StrongPass!2027"
	pwHash, err := HashPassword(pw)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	secret, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	plainCodes, hashes, err := GenerateRecoveryCodes(2)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes: %v", err)
	}
	hub := NewHub(Config{
		PasswordHash:       pwHash,
		TOTPSecret:         secret,
		TOTPRecoveryHashes: hashes,
	})
	mux := http.NewServeMux()
	hub.RegisterAPI(mux, APIOptions{})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	const workers = 10
	start := make(chan struct{})
	var wg sync.WaitGroup
	var okMu sync.Mutex
	okCount := 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			st, _, _ := apiDo(t, ts, http.MethodPost, "/api/auth/login", "", map[string]any{
				"password":      pw,
				"recovery_code": plainCodes[0],
			})
			if st == http.StatusOK {
				okMu.Lock()
				okCount++
				okMu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()

	if okCount != 1 {
		t.Fatalf("expected exactly 1 concurrent recovery code login to succeed, got %d", okCount)
	}
}
