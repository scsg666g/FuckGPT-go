package accounts

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

const defaultChatGPTClientID = "app_EMoamEEZ73f0CkXaXp7hrann"

// ExportArtifact mirrors application.account_exports.ExportArtifact.
type ExportArtifact struct {
	Filename  string
	MediaType string
	Content   []byte
}

// ExportSelection mirrors domain.accounts.AccountExportSelection.
type ExportSelection struct {
	Platform     string
	IDs          []int
	SelectAll    bool
	StatusFilter string
	SearchFilter string
	Filters      AccountFilters
}

func (s ExportSelection) normalizedFilters() AccountFilters {
	f := s.Filters
	if f.SortBy == "" {
		f.SortBy = "created_at"
	}
	if f.SortOrder == "" {
		f.SortOrder = "desc"
	}
	return f
}

func chatGPTPayload(item *AccountRecord) struct {
	ID            int
	Email         string
	Password      string
	ClientID      string
	AccountID     string
	WorkspaceID   string
	AccessToken   string
	RefreshToken  string
	IDToken       string
	SessionToken  string
	Cookies       string
	EmailService  string
	RegisteredAt  any
	LastRefresh   any
	ExpiresAt     any
	Status        string
	ExpiresAtUnix int64
} {
	type payloadT = struct {
		ID            int
		Email         string
		Password      string
		ClientID      string
		AccountID     string
		WorkspaceID   string
		AccessToken   string
		RefreshToken  string
		IDToken       string
		SessionToken  string
		Cookies       string
		EmailService  string
		RegisteredAt  any
		LastRefresh   any
		ExpiresAt     any
		Status        string
		ExpiresAtUnix int64
	}
	accessToken := credentialValue(item, "platform", "access_token", "accessToken", "legacy_token")
	refreshToken := credentialValue(item, "platform", "refresh_token", "refreshToken")
	idToken := credentialValue(item, "platform", "id_token", "idToken")
	sessionToken := credentialValue(item, "platform", "session_token", "sessionToken")
	workspaceID := credentialValue(item, "platform", "workspace_id", "workspaceId")
	jwtPayload := map[string]any{}
	if accessToken != "" {
		jwtPayload = decodeJWTPayload(accessToken)
	}
	authInfo := chatGPTAuthInfo(accessToken, idToken)
	clientID := credentialValue(item, "platform", "client_id", "clientId")
	if clientID == "" {
		clientID = text(jwtPayload["client_id"])
	}
	if clientID == "" {
		clientID = defaultChatGPTClientID
	}
	cookies := credentialValue(item, "platform", "cookies", "cookie")
	accountID := firstText(item.UserID, credentialValue(item, "platform", "account_id", "chatgpt_account_id"))
	if accountID == "" {
		accountID = firstText(authInfo["chatgpt_account_id"], authInfo["account_id"])
	}
	if workspaceID == "" {
		workspaceID = text(authInfo["organization_id"])
	}
	var expiresAt any
	if exp, ok := jwtInt(jwtPayload, "exp"); ok && exp > 0 {
		expiresAt = time.Unix(exp, 0).UTC()
	}
	lastRefresh := item.UpdatedAt
	if iat, ok := jwtInt(jwtPayload, "iat"); ok && iat > 0 {
		lastRefresh = time.Unix(iat, 0).UTC()
	}
	emailService := mailboxProviderName(item)
	var expiresAtUnix int64
	if t, ok := expiresAt.(time.Time); ok {
		expiresAtUnix = t.Unix()
	}
	return payloadT{
		ID: item.ID, Email: item.Email, Password: item.Password, ClientID: clientID,
		AccountID: accountID, WorkspaceID: workspaceID, AccessToken: accessToken,
		RefreshToken: refreshToken, IDToken: idToken, SessionToken: sessionToken,
		Cookies: cookies, EmailService: emailService,
		RegisteredAt: serializeDTValue(item.CreatedAt), LastRefresh: serializeDTValue(lastRefresh),
		ExpiresAt: serializeDTValue(expiresAt), Status: item.DisplayStatus,
		ExpiresAtUnix: expiresAtUnix,
	}
}

func credentialValue(item *AccountRecord, scope string, keys ...string) string {
	for _, key := range keys {
		for _, raw := range item.Credentials {
			cred, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if text(cred["scope"]) == scope && text(cred["key"]) == key && pyTruthy(cred["value"]) {
				return text(cred["value"])
			}
		}
	}
	return ""
}

func codexViewValue(item *AccountRecord, key string) string {
	codex := safeDict(item.AccountView["codex"])
	v := codex[key]
	if !isNilOrEmpty(v) {
		return pyString(v)
	}
	return ""
}

func mailboxProviderName(item *AccountRecord) string {
	for _, raw := range item.ProviderResources {
		resource := safeDict(raw)
		if text(resource["resource_type"]) == "mailbox" && pyTruthy(resource["provider_name"]) {
			return text(resource["provider_name"])
		}
	}
	for _, raw := range item.ProviderAccounts {
		pa := safeDict(raw)
		if text(pa["provider_type"]) == "mailbox" && pyTruthy(pa["provider_name"]) {
			return text(pa["provider_name"])
		}
	}
	return ""
}

func chatGPTAuthInfo(tokens ...string) map[string]any {
	merged := map[string]any{}
	for _, token := range tokens {
		if token == "" {
			continue
		}
		payload := decodeJWTPayload(token)
		if auth, ok := payload["https://api.openai.com/auth"].(map[string]any); ok {
			for k, v := range auth {
				if isNoneOrEmptyContainer(v) {
					continue
				}
				merged[k] = v
			}
		}
	}
	return merged
}

// cpaTokenJSON preserves cpa_upload.generate_token_json key order.
type cpaTokenJSON struct {
	AccessToken  string `json:"access_token"`
	AccountID    string `json:"account_id"`
	Email        string `json:"email"`
	Expired      string `json:"expired"`
	IDToken      string `json:"id_token"`
	LastRefresh  string `json:"last_refresh"`
	RefreshToken string `json:"refresh_token"`
	Type         string `json:"type"`
}

var cpaZone = time.FixedZone("CST", 8*3600)

func formatCPATimestamp(v any) string {
	if isNilOrEmpty(v) {
		return ""
	}
	var t time.Time
	ok := false
	switch val := v.(type) {
	case time.Time:
		t, ok = val, true
	case int:
		t, ok = time.Unix(int64(val), 0), true
	case int64:
		t, ok = time.Unix(val, 0), true
	case float64:
		t, ok = time.Unix(int64(val), 0), true
	default:
		if parsed, ok2 := parseFlexibleTime(val); ok2 {
			t, ok = parsed, true
		}
	}
	if !ok {
		return strings.TrimSpace(strOf(v))
	}
	return t.In(cpaZone).Format("2006-01-02T15:04:05+08:00")
}

func cpaNetworkAccountID(accessToken, sessionToken string) string {
	if accessToken != "" {
		client := &http.Client{Timeout: 15 * time.Second}
		req, err := http.NewRequest("GET", "https://chatgpt.com/backend-api/me", nil)
		if err == nil {
			req.Header.Set("authorization", "Bearer "+accessToken)
			req.Header.Set("accept", "application/json")
			resp, err := client.Do(req)
			if err == nil {
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode == 200 {
					dec := json.NewDecoder(bytes.NewReader(body))
					dec.UseNumber()
					var me map[string]any
					if dec.Decode(&me) == nil {
						if accountsMap, ok := me["accounts"].(map[string]any); ok {
							for _, raw := range accountsMap {
								acct, _ := raw.(map[string]any)
								if account, ok := acct["account"].(map[string]any); ok {
									if aid := text(account["account_id"]); aid != "" {
										return aid
									}
								}
							}
						}
						if id := text(me["id"]); id != "" {
							return id
						}
					}
				}
			}
		}
	}
	if sessionToken != "" {
		client := &http.Client{Timeout: 15 * time.Second}
		req, err := http.NewRequest("GET", "https://chatgpt.com/api/auth/session", nil)
		if err == nil {
			req.Header.Set("accept", "application/json")
			req.AddCookie(&http.Cookie{Name: "__Secure-next-auth.session-token", Value: sessionToken, Domain: ".chatgpt.com", Path: "/"})
			resp, err := client.Do(req)
			if err == nil {
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode == 200 {
					dec := json.NewDecoder(bytes.NewReader(body))
					dec.UseNumber()
					var data map[string]any
					if dec.Decode(&data) == nil {
						if newAT := text(data["accessToken"]); newAT != "" {
							payload := decodeJWTPayload(newAT)
							auth := safeDict(payload["https://api.openai.com/auth"])
							if aid := text(auth["chatgpt_account_id"]); aid != "" {
								return aid
							}
						}
					}
				}
			}
		}
	}
	return ""
}

func generateCPATokenJSON(item *AccountRecord) cpaTokenJSON {
	payload := chatGPTPayload(item)
	accessToken := payload.AccessToken
	refreshToken := payload.RefreshToken
	idToken := payload.IDToken
	sessionToken := payload.SessionToken
	expiredStr := formatCPATimestamp(payload.ExpiresAt)
	accountID := payload.AccountID
	if accountID == "" && idToken != "" {
		p := decodeJWTPayload(idToken)
		auth := safeDict(p["https://api.openai.com/auth"])
		accountID = text(auth["chatgpt_account_id"])
	}
	if accountID == "" && accessToken != "" {
		p := decodeJWTPayload(accessToken)
		auth := safeDict(p["https://api.openai.com/auth"])
		accountID = text(auth["chatgpt_account_id"])
	}
	if expiredStr == "" && accessToken != "" {
		p := decodeJWTPayload(accessToken)
		if exp, ok := jwtInt(p, "exp"); ok && exp > 0 {
			expiredStr = formatCPATimestamp(time.Unix(exp, 0))
		}
	}
	if accountID == "" {
		accountID = cpaNetworkAccountID(accessToken, sessionToken)
	}
	lastRefresh := formatCPATimestamp(payload.LastRefresh)
	if lastRefresh == "" && accessToken != "" {
		p := decodeJWTPayload(accessToken)
		if iat, ok := jwtInt(p, "iat"); ok && iat > 0 {
			lastRefresh = formatCPATimestamp(time.Unix(iat, 0))
		}
	}
	if lastRefresh == "" {
		lastRefresh = time.Now().In(cpaZone).Format("2006-01-02T15:04:05+08:00")
	}
	return cpaTokenJSON{
		AccessToken: accessToken, AccountID: accountID, Email: item.Email,
		Expired: expiredStr, IDToken: idToken, LastRefresh: lastRefresh,
		RefreshToken: refreshToken, Type: "codex",
	}
}

type codexTokenJSON struct {
	Type         string `json:"type"`
	IDToken      string `json:"id_token"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	AccountID    string `json:"account_id"`
	LastRefresh  string `json:"last_refresh"`
	Email        string `json:"email"`
	Expired      string `json:"expired"`
	AccountNote  string `json:"account_note"`
}

func makeCockpitToken(item *AccountRecord) codexTokenJSON {
	payload := chatGPTPayload(item)
	accessToken := firstText(credentialValue(item, "codex", "codex_access_token"), payload.AccessToken)
	refreshToken := firstText(credentialValue(item, "codex", "codex_refresh_token"), payload.RefreshToken)
	idToken := firstText(credentialValue(item, "codex", "codex_id_token"), payload.IDToken)
	authInfo := chatGPTAuthInfo(accessToken, idToken)
	accountID := firstText(
		codexViewValue(item, "account_id"),
		credentialValue(item, "codex", "codex_account_id"),
		authInfo["chatgpt_account_id"],
		authInfo["account_id"],
		payload.AccountID,
	)
	email := firstText(
		codexViewValue(item, "email"),
		credentialValue(item, "codex", "codex_email"),
		payload.Email,
	)
	lastRefresh := firstText(
		codexViewValue(item, "last_refresh"),
		credentialValue(item, "codex", "codex_last_refresh"),
		payload.LastRefresh,
	)
	expired := firstText(
		codexViewValue(item, "expires_at"),
		credentialValue(item, "codex", "codex_expires_at"),
	)
	if expired == "" && accessToken != "" {
		p := decodeJWTPayload(accessToken)
		if exp, ok := jwtInt(p, "exp"); ok && exp > 0 {
			expired = serializeISO(time.Unix(exp, 0).UTC())
		}
	}
	return codexTokenJSON{
		Type: "codex", IDToken: idToken, AccessToken: accessToken, RefreshToken: refreshToken,
		AccountID: accountID, LastRefresh: lastRefresh, Email: email, Expired: expired,
		AccountNote: "",
	}
}

// MakeCPAPayload mirrors account_pushes.make_cpa_payload (same as codex cockpit token).
func MakeCPAPayload(item *AccountRecord) map[string]any {
	token := makeCockpitToken(item)
	return map[string]any{
		"type": token.Type, "id_token": token.IDToken, "access_token": token.AccessToken,
		"refresh_token": token.RefreshToken, "account_id": token.AccountID,
		"last_refresh": token.LastRefresh, "email": token.Email, "expired": token.Expired,
		"account_note": token.AccountNote,
	}
}

type sub2apiAccount struct {
	Name               string         `json:"name"`
	Platform           string         `json:"platform"`
	Type               string         `json:"type"`
	Credentials        map[string]any `json:"credentials"`
	Extra              map[string]any `json:"extra"`
	Concurrency        int            `json:"concurrency"`
	Priority           int            `json:"priority"`
	RateMultiplier     int            `json:"rate_multiplier"`
	AutoPauseOnExpired bool           `json:"auto_pause_on_expired"`
}

type sub2apiExport struct {
	Proxies  []any            `json:"proxies"`
	Accounts []sub2apiAccount `json:"accounts"`
}

func makeSub2apiJSON(item *AccountRecord) sub2apiExport {
	payload := chatGPTPayload(item)
	modelMapping := map[string]any{
		"gpt-5.1": "gpt-5.1", "gpt-5.1-codex": "gpt-5.1-codex",
		"gpt-5.1-codex-max": "gpt-5.1-codex-max", "gpt-5.1-codex-mini": "gpt-5.1-codex-mini",
		"gpt-5.2": "gpt-5.2", "gpt-5.2-codex": "gpt-5.2-codex",
	}
	acc := sub2apiAccount{
		Name: payload.Email, Platform: "openai", Type: "oauth",
		Credentials: map[string]any{
			"access_token": payload.AccessToken, "chatgpt_account_id": payload.AccountID,
			"chatgpt_user_id": "", "client_id": payload.ClientID,
			"expires_at": payload.ExpiresAtUnix, "expires_in": 863999,
			"model_mapping": modelMapping, "organization_id": payload.WorkspaceID,
			"refresh_token": payload.RefreshToken,
		},
		Extra: map[string]any{}, Concurrency: 10, Priority: 1,
		RateMultiplier: 1, AutoPauseOnExpired: true,
	}
	return sub2apiExport{Proxies: []any{}, Accounts: []sub2apiAccount{acc}}
}

// MakeSub2apiPayload builds the public Sub2Api export shape as a generic map.
func MakeSub2apiPayload(item *AccountRecord) map[string]any {
	export := makeSub2apiJSON(item)
	accounts := make([]any, len(export.Accounts))
	for i, acc := range export.Accounts {
		accounts[i] = map[string]any{
			"name": acc.Name, "platform": acc.Platform, "type": acc.Type,
			"credentials": acc.Credentials, "extra": acc.Extra,
			"concurrency": acc.Concurrency, "priority": acc.Priority,
			"rate_multiplier": acc.RateMultiplier, "auto_pause_on_expired": acc.AutoPauseOnExpired,
		}
	}
	return map[string]any{"proxies": []any{}, "accounts": accounts}
}

// MakeCodexInventoryPayload mirrors application.account_exports.make_codex_inventory_payload.
func MakeCodexInventoryPayload(item *AccountRecord) (map[string]any, error) {
	accessToken := credentialValue(item, "codex", "codex_access_token", "access_token")
	refreshToken := credentialValue(item, "codex", "codex_refresh_token", "refresh_token")
	email := firstText(
		codexViewValue(item, "email"),
		credentialValue(item, "codex", "codex_email", "email"),
		item.Email,
	)
	if accessToken == "" {
		return nil, core.Err(400, "账号缺少 Codex access_token")
	}
	if refreshToken == "" {
		return nil, core.Err(400, "账号缺少 Codex refresh_token")
	}
	if email == "" {
		return nil, core.Err(400, "账号缺少邮箱")
	}
	return map[string]any{"data": map[string]any{
		"access_token": accessToken, "refresh_token": refreshToken,
		"email": email, "type": "codex",
	}}, nil
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func isoOrEmpty(v any) string {
	s := serializeDTValue(v)
	if s == nil {
		return ""
	}
	if str, ok := s.(string); ok {
		return str
	}
	return ""
}

func makeAny2apiKiroAccount(item *AccountRecord) map[string]any {
	accessToken := credentialValue(item, "platform", "accessToken", "access_token", "legacy_token")
	name := item.Email
	if name == "" {
		name = "Kiro Account"
	}
	updated := isoOrEmpty(item.UpdatedAt)
	if updated == "" {
		updated = isoOrEmpty(item.CreatedAt)
	}
	return map[string]any{
		"id": newUUID(), "name": name, "accessToken": accessToken,
		"machineId": newUUID(), "preferredEndpoint": "", "active": true, "updatedAt": updated,
	}
}

func makeAny2apiGrokToken(item *AccountRecord) map[string]any {
	cookieToken := firstText(credentialValue(item, "platform", "sso"), credentialValue(item, "platform", "sso_rw"))
	name := item.Email
	if name == "" {
		name = "Grok Token"
	}
	updated := isoOrEmpty(item.UpdatedAt)
	if updated == "" {
		updated = isoOrEmpty(item.CreatedAt)
	}
	return map[string]any{
		"id": newUUID(), "name": name, "cookieToken": cookieToken,
		"active": true, "updatedAt": updated,
	}
}

func buildAny2apiAdminConfig(items []*AccountRecord) map[string]any {
	kiroAccounts := []any{}
	grokTokens := []any{}
	cursorConfig := map[string]any{}
	blinkConfig := map[string]any{}
	chatgptConfig := map[string]any{}
	for _, item := range items {
		switch item.Platform {
		case "kiro":
			kiroAccounts = append(kiroAccounts, makeAny2apiKiroAccount(item))
		case "grok":
			grokTokens = append(grokTokens, makeAny2apiGrokToken(item))
		case "cursor":
			token := credentialValue(item, "platform", "session_token", "sessionToken", "wos_session", "legacy_token")
			if token != "" {
				cursorConfig = map[string]any{"cookie": "WorkosCursorSessionToken=" + token}
			}
		case "blink":
			refresh := credentialValue(item, "platform", "firebase_refresh_token", "refresh_token", "refreshToken")
			idToken := credentialValue(item, "platform", "id_token", "idToken")
			session := credentialValue(item, "platform", "session_token", "sessionToken")
			slug := credentialValue(item, "platform", "workspace_slug", "workspaceSlug")
			if refresh != "" || idToken != "" {
				blinkConfig = map[string]any{
					"refreshToken": refresh, "idToken": idToken,
					"sessionToken": session, "workspaceSlug": slug,
				}
			}
		case "chatgpt":
			token := credentialValue(item, "platform", "access_token", "accessToken", "legacy_token")
			if token != "" {
				chatgptConfig = map[string]any{"token": token}
			}
		}
	}
	providers := map[string]any{}
	if len(kiroAccounts) > 0 {
		providers["kiroAccounts"] = kiroAccounts
	}
	if len(grokTokens) > 0 {
		providers["grokTokens"] = grokTokens
	}
	if len(cursorConfig) > 0 {
		providers["cursorConfig"] = cursorConfig
	}
	if len(blinkConfig) > 0 {
		providers["blinkConfig"] = blinkConfig
	}
	if len(chatgptConfig) > 0 {
		providers["chatgptConfig"] = chatgptConfig
	}
	defaultProvider := "cursor"
	if len(kiroAccounts) > 0 {
		defaultProvider = "kiro"
	}
	return map[string]any{
		"settings": map[string]any{
			"adminPassword": "changeme", "apiKey": "0000", "defaultProvider": defaultProvider,
		},
		"providers": providers,
	}
}

func jsonIndent(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out
}

func timestampName(prefix, suffix string) string {
	return prefix + "_" + time.Now().Format("20060102_150405") + "." + suffix
}

type zipEntry struct {
	name    string
	content []byte
}

func buildZip(entries []zipEntry) []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, entry := range entries {
		f, err := w.Create(entry.name)
		if err == nil {
			_, _ = f.Write(entry.content)
		}
	}
	_ = w.Close()
	return buf.Bytes()
}

// ExportsService mirrors application.account_exports.AccountExportsService.
type ExportsService struct{}

func (s ExportsService) loadChatGPTItems(selection ExportSelection) ([]*AccountRecord, error) {
	platform := selection.Platform
	if platform == "" {
		platform = "chatgpt"
	}
	if platform != "chatgpt" {
		return nil, core.Err(400, "仅支持 ChatGPT 账号导出")
	}
	return SelectForExport(platform, selection.IDs, selection.SelectAll, selection.StatusFilter, selection.SearchFilter, selection.normalizedFilters()), nil
}

type chatgptJSONExportRow struct {
	Email        string `json:"email"`
	Password     string `json:"password"`
	ClientID     string `json:"client_id"`
	AccountID    string `json:"account_id"`
	WorkspaceID  string `json:"workspace_id"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	SessionToken string `json:"session_token"`
	EmailService string `json:"email_service"`
	RegisteredAt any    `json:"registered_at"`
	LastRefresh  any    `json:"last_refresh"`
	ExpiresAt    any    `json:"expires_at"`
	Status       string `json:"status"`
}

// ExportChatGPTJSON mirrors export_chatgpt_json.
func (s ExportsService) ExportChatGPTJSON(selection ExportSelection) (ExportArtifact, error) {
	items, err := s.loadChatGPTItems(selection)
	if err != nil {
		return ExportArtifact{}, err
	}
	rows := make([]chatgptJSONExportRow, 0, len(items))
	for _, item := range items {
		p := chatGPTPayload(item)
		rows = append(rows, chatgptJSONExportRow{
			Email: p.Email, Password: p.Password, ClientID: p.ClientID, AccountID: p.AccountID,
			WorkspaceID: p.WorkspaceID, AccessToken: p.AccessToken, RefreshToken: p.RefreshToken,
			IDToken: p.IDToken, SessionToken: p.SessionToken, EmailService: p.EmailService,
			RegisteredAt: p.RegisteredAt, LastRefresh: p.LastRefresh, ExpiresAt: p.ExpiresAt,
			Status: p.Status,
		})
	}
	return ExportArtifact{
		Filename: timestampName("accounts", "json"), MediaType: "application/json",
		Content: jsonIndent(rows),
	}, nil
}

// ExportChatGPTCSV mirrors export_chatgpt_csv.
func (s ExportsService) ExportChatGPTCSV(selection ExportSelection) (ExportArtifact, error) {
	items, err := s.loadChatGPTItems(selection)
	if err != nil {
		return ExportArtifact{}, err
	}
	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	writer.UseCRLF = true
	_ = writer.Write([]string{
		"ID", "Email", "Password", "Client ID", "Account ID", "Workspace ID",
		"Access Token", "Refresh Token", "ID Token", "Session Token",
		"Email Service", "Status", "Registered At", "Last Refresh", "Expires At",
	})
	for _, item := range items {
		p := chatGPTPayload(item)
		orEmpty := func(v any) string {
			if pv, ok := v.(string); ok {
				return pv
			}
			return ""
		}
		_ = writer.Write([]string{
			fmt.Sprintf("%d", p.ID), p.Email, p.Password, p.ClientID, p.AccountID, p.WorkspaceID,
			p.AccessToken, p.RefreshToken, p.IDToken, p.SessionToken, p.EmailService, p.Status,
			orEmpty(p.RegisteredAt), orEmpty(p.LastRefresh), orEmpty(p.ExpiresAt),
		})
	}
	writer.Flush()
	return ExportArtifact{
		Filename: timestampName("accounts", "csv"), MediaType: "text/csv",
		Content: buf.Bytes(),
	}, nil
}

// ExportChatGPTSub2API mirrors export_chatgpt_sub2api.
func (s ExportsService) ExportChatGPTSub2API(selection ExportSelection) (ExportArtifact, error) {
	items, err := s.loadChatGPTItems(selection)
	if err != nil {
		return ExportArtifact{}, err
	}
	if len(items) == 1 {
		item := items[0]
		return ExportArtifact{
			Filename: item.Email + "_sub2api.json", MediaType: "application/json",
			Content: jsonIndent(makeSub2apiJSON(item)),
		}, nil
	}
	entries := make([]zipEntry, 0, len(items))
	for _, item := range items {
		entries = append(entries, zipEntry{name: item.Email + "_sub2api.json", content: jsonIndent(makeSub2apiJSON(item))})
	}
	return ExportArtifact{
		Filename: timestampName("sub2api_tokens", "zip"), MediaType: "application/zip",
		Content: buildZip(entries),
	}, nil
}

// ExportChatGPTCpa mirrors export_chatgpt_cpa.
func (s ExportsService) ExportChatGPTCpa(selection ExportSelection) (ExportArtifact, error) {
	items, err := s.loadChatGPTItems(selection)
	if err != nil {
		return ExportArtifact{}, err
	}
	if len(items) == 1 {
		item := items[0]
		return ExportArtifact{
			Filename: item.Email + ".json", MediaType: "application/json",
			Content: jsonIndent(generateCPATokenJSON(item)),
		}, nil
	}
	entries := make([]zipEntry, 0, len(items))
	for _, item := range items {
		entries = append(entries, zipEntry{name: item.Email + ".json", content: jsonIndent(generateCPATokenJSON(item))})
	}
	return ExportArtifact{
		Filename: timestampName("cpa_tokens", "zip"), MediaType: "application/zip",
		Content: buildZip(entries),
	}, nil
}

// ExportChatGPTCodex mirrors export_chatgpt_codex.
func (s ExportsService) ExportChatGPTCodex(selection ExportSelection) (ExportArtifact, error) {
	items, err := s.loadChatGPTItems(selection)
	if err != nil {
		return ExportArtifact{}, err
	}
	if len(items) == 1 {
		item := items[0]
		return ExportArtifact{
			Filename: item.Email + "_codex.json", MediaType: "application/json",
			Content: jsonIndent(makeCockpitToken(item)),
		}, nil
	}
	entries := make([]zipEntry, 0, len(items))
	for _, item := range items {
		entries = append(entries, zipEntry{name: item.Email + "_codex.json", content: jsonIndent(makeCockpitToken(item))})
	}
	return ExportArtifact{
		Filename: timestampName("codex_tokens", "zip"), MediaType: "application/zip",
		Content: buildZip(entries),
	}, nil
}

// ExportAny2API mirrors export_any2api.
func (s ExportsService) ExportAny2API(selection ExportSelection) (ExportArtifact, error) {
	items := SelectForExport(selection.Platform, selection.IDs, selection.SelectAll, selection.StatusFilter, selection.SearchFilter, selection.normalizedFilters())
	config := buildAny2apiAdminConfig(items)
	return ExportArtifact{
		Filename: timestampName("any2api_admin", "json"), MediaType: "application/json",
		Content: jsonIndent(config),
	}, nil
}

// Package-level export wrappers.
func ExportChatGPTJSON(selection ExportSelection) (ExportArtifact, error) {
	return ExportsService{}.ExportChatGPTJSON(selection)
}
func ExportChatGPTCSV(selection ExportSelection) (ExportArtifact, error) {
	return ExportsService{}.ExportChatGPTCSV(selection)
}
func ExportChatGPTSub2API(selection ExportSelection) (ExportArtifact, error) {
	return ExportsService{}.ExportChatGPTSub2API(selection)
}
func ExportChatGPTCpa(selection ExportSelection) (ExportArtifact, error) {
	return ExportsService{}.ExportChatGPTCpa(selection)
}
func ExportChatGPTCodex(selection ExportSelection) (ExportArtifact, error) {
	return ExportsService{}.ExportChatGPTCodex(selection)
}
func ExportAny2API(selection ExportSelection) (ExportArtifact, error) {
	return ExportsService{}.ExportAny2API(selection)
}

var _ = url.QueryEscape
var _ = strings.TrimSpace
