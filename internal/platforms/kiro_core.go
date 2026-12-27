package platforms

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	kiroAppURL      = "https://app.kiro.dev"
	kiroSigninURL   = "https://us-east-1.signin.aws"
	kiroDirectoryID = "d-9067642ac7"
	kiroProfileURL  = "https://profile.aws.amazon.com"
	kiroPortalBase  = "https://portal.sso.us-east-1.amazonaws.com"
)

var (
	kiroWshRe     = regexp.MustCompile(`workflowStateHandle=([^&#]+)`)
	kiroWFIDRe    = regexp.MustCompile(`workflowID=([^&#]+)`)
	kiroResultHRe = regexp.MustCompile(`workflowResultHandle=([^&#]+)`)
)

func kiroPKCE() (string, string) {
	verifier := tokenURLSafe(43)
	challenge := base64URLEncode(sha256Bytes(verifier))
	return verifier, challenge
}

func sha256Bytes(text string) []byte {
	sum := sha256.Sum256([]byte(text))
	return sum[:]
}

func kiroVID() string {
	return fmt.Sprintf("%d-%s", time.Now().UnixMilli(), randomCharset(12, "abcdefghijklmnopqrstuvwxyz0123456789"))
}

func kiroUbid() string {
	return fmt.Sprintf("%d-%d-%d", randIntRange(100, 999), randIntRange(1000000, 9999999), randIntRange(1000000, 9999999))
}

func kiroProfileHeadersBase(uv map[string]string) map[string]string {
	return map[string]string{
		"accept":          "*/*",
		"accept-language": "zh-CN,zh;q=0.9",
		"content-type":    "application/json;charset=UTF-8",
		"origin":          kiroProfileURL,
		"priority":        "u=1, i",
		"sec-fetch-site":  "same-origin",
		"sec-fetch-mode":  "cors",
		"sec-fetch-dest":  "empty",
	}
}

type kiroRegister struct {
	tag                  string
	proxy                string
	logFn                func(string)
	client               *httpClient
	cv                   string
	cc                   string
	state                string
	vid                  string
	wsh                  string
	sid                  string
	profileWFID          string
	profileWFState       string
	awsd2cToken          string
	tesVisitorID         string
	profileUbid          string
	awsUbidMain          string
	canvasHash           int64
	loginWsh             string
	signupWsh            string
	platformUbid         string
	portalCSRFToken      string
	orchestratorID       string
	callbackURL          string
	workflowResultHandle string
	step11State          string
	profileLoadTS        time.Time
	signupRegURL         string
}

func newKiroRegister(proxy, tag string, logFn func(string)) *kiroRegister {
	if logFn == nil {
		logFn = func(string) {}
	}
	client := newHTTPClient(proxy, 60*time.Second, false)
	client.ua = kiroUA()["user-agent"]
	cv, cc := kiroPKCE()
	return &kiroRegister{
		tag: tag, proxy: strings.TrimSpace(proxy), logFn: logFn, client: client,
		cv: cv, cc: cc, state: uuidV4(), vid: kiroVID(),
		profileUbid: kiroUbid(), platformUbid: kiroUbid(),
		canvasHash: int64(randIntRange(1000000000, 2147483647)),
	}
}

func (k *kiroRegister) log(message string) {
	if k.logFn != nil {
		k.logFn(message)
	}
}

func (k *kiroRegister) syncCookies() {
	if v := strings.TrimSpace(k.client.jar.value("aws-ubid-main")); v != "" {
		k.awsUbidMain = v
	}
}

func (k *kiroRegister) setupSigninJSCookies() {
	domain := "us-east-1.signin.aws"
	k.client.jar.delete("platform-ubid", domain, "/platform")
	k.client.jar.set("platform-ubid", k.platformUbid, domain, "/platform")
}

func (k *kiroRegister) updateDirectoryCSRFWithSignup() {
	domain := "us-east-1.signin.aws"
	wfByDomain := map[string]string{}
	type dirEntry struct{ value, path string }
	dirByDomain := map[string]dirEntry{}
	dirCSRFPath := "/platform/" + kiroDirectoryID
	for _, ck := range k.client.jar.list() {
		if !strings.Contains(ck.Domain, "signin.aws") {
			continue
		}
		if ck.Name == "workflow-csrf-token" {
			wfByDomain[ck.Domain] = ck.Value
		} else if ck.Name == "directory-csrf-token" {
			dirByDomain[ck.Domain] = dirEntry{ck.Value, ck.Path}
		}
	}
	wfVal := wfByDomain[domain]
	dirVal := ""
	if entry, ok := dirByDomain[domain]; ok {
		dirVal = entry.value
		if entry.path != "" {
			dirCSRFPath = entry.path
		}
	} else if entry, ok := dirByDomain["."+domain]; ok {
		dirVal = entry.value
		if entry.path != "" {
			dirCSRFPath = entry.path
		}
	}
	if wfVal == "" {
		if entry, ok := wfByDomain["."+domain]; ok {
			wfVal = entry
		}
	}
	if wfVal == "" || dirVal == "" {
		k.log(fmt.Sprintf("  ⚠️ _update_directory_csrf: wf=%v dir=%v", wfVal != "", dirVal != ""))
		return
	}
	wfDecodedRaw, err1 := url.PathUnescape(wfVal)
	dirDecodedRaw, err2 := url.PathUnescape(dirVal)
	if err1 != nil || err2 != nil {
		k.log(fmt.Sprintf("  ⚠️ 更新 directory-csrf-token 失败: %v", firstNonEmptyStr(errText(err1), errText(err2))))
		return
	}
	wfDecoded := jsonObjectFromString(wfDecodedRaw)
	dirDecoded := jsonObjectFromString(dirDecodedRaw)
	signupToken := strVal(wfDecoded["signupCsrfToken"])
	if signupToken != "" {
		if _, exists := dirDecoded["signupCsrfToken"]; !exists {
			dirDecoded["signupCsrfToken"] = signupToken
			compact, _ := json.Marshal(dirDecoded)
			newVal := pythonQuote(string(compact), "")
			k.client.jar.deleteByName("directory-csrf-token")
			k.client.jar.set("directory-csrf-token", newVal, domain, dirCSRFPath)
			k.log(fmt.Sprintf("  ★ directory-csrf-token 已添加 signupCsrfToken=%s", truncateText(signupToken, 12)))
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (k *kiroRegister) genSigninFwcim() string {
	locURL := fmt.Sprintf("%s/platform/%s/signup?workflowStateHandle=%s", kiroSigninURL, kiroDirectoryID, k.wsh)
	ubid := k.awsUbidMain
	if ubid == "" {
		ubid = k.platformUbid
	}
	return kiroGenFwcim(locURL, ubid, k.canvasHash)
}

func (k *kiroRegister) exec(stepID string, inputs []any, prefix, actionID string, extraFields map[string]any) map[string]any {
	rawurl := fmt.Sprintf("%s/platform/%s%s/api/execute", kiroSigninURL, kiroDirectoryID, prefix)
	if inputs == nil {
		inputs = []any{}
	}
	body := map[string]any{
		"stepId":              stepID,
		"workflowStateHandle": k.wsh,
		"inputs":              inputs,
		"requestId":           uuidV4(),
	}
	if actionID != "" {
		body["actionId"] = actionID
	}
	for key, value := range extraFields {
		body[key] = value
	}
	headers := mergeHeaders(kiroUA(), map[string]string{
		"accept":       "application/json",
		"content-type": "application/json",
		"origin":       kiroSigninURL,
		"referer":      fmt.Sprintf("%s/platform/%s/login", kiroSigninURL, kiroDirectoryID),
	})
	k.log(fmt.Sprintf("  POST %s", rawurl))
	k.log(fmt.Sprintf("  stepId='%s' actionId=%s wsh=%s...", stepID, actionID, truncateText(k.wsh, 40)))
	resp, err := k.client.postJSON(rawurl, body, headers, true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ %v", err))
		return nil
	}
	k.syncCookies()
	k.log(fmt.Sprintf("  Status: %d", resp.StatusCode))
	if resp.StatusCode != 200 {
		k.log(fmt.Sprintf("  ❌ %d: %s", resp.StatusCode, truncateText(resp.Text, 500)))
		return nil
	}
	d := resp.jsonMap()
	if len(d) == 0 {
		k.log(fmt.Sprintf("  ❌ 非JSON: %s", truncateText(resp.Text, 300)))
		return nil
	}
	if wsh := strings.TrimSpace(strVal(d["workflowStateHandle"])); wsh != "" {
		k.wsh = wsh
	}
	if v, exists := d["stepId"]; exists && v != nil {
		k.sid = strVal(v)
	}
	k.log(fmt.Sprintf("  → sid=%s wsh=%s...", k.sid, truncateText(k.wsh, 40)))
	k.log(fmt.Sprintf("  Resp: %s", truncateText(marshalCompact(d), 400)))
	return d
}

func (k *kiroRegister) setupProfileCookies() {
	k.client.jar.set("i18next", "zh-CN", "profile.aws.amazon.com", "/")
	if k.awsUbidMain != "" {
		k.client.jar.set("aws-ubid-main", k.awsUbidMain, ".amazon.com", "/")
	}
	awsccc := fmt.Sprintf(`{"e":1,"p":1,"f":1,"a":1,"i":"%s","v":"1"}`, uuidV4())
	k.client.jar.set("awsccc", base64.StdEncoding.EncodeToString([]byte(awsccc)), "profile.aws.amazon.com", "/")
	k.client.jar.set("aws-user-profile-ubid", k.profileUbid, "profile.aws.amazon.com", "/")
}

func (k *kiroRegister) browserData(pageName, eventType string) map[string]any {
	elapsed := 0
	if !k.profileLoadTS.IsZero() {
		elapsed = int(time.Since(k.profileLoadTS).Milliseconds())
	}
	locURL := fmt.Sprintf("%s/platform/%s/login?workflowStateHandle=%s", kiroSigninURL, kiroDirectoryID, k.wsh)
	ubidMain := k.awsUbidMain
	if ubidMain == "" {
		ubidMain = kiroUbid()
	}
	fp := kiroGenFwcim(locURL, ubidMain, k.canvasHash)
	timeSpent := elapsed
	if randSpent := randIntRange(2000, 5000); randSpent > timeSpent {
		timeSpent = randSpent
	}
	attrs := map[string]any{
		"fingerprint":     fp,
		"eventTimestamp":  time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		"timeSpentOnPage": strconv.Itoa(timeSpent),
		"eventType":       eventType,
		"ubid":            k.profileUbid,
	}
	if pageName != "" {
		attrs["pageName"] = pageName
	}
	if k.tesVisitorID != "" {
		attrs["visitorId"] = k.tesVisitorID
	}
	return map[string]any{"attributes": attrs, "cookies": map[string]any{}}
}

func (k *kiroRegister) profileHeaders() map[string]string {
	headers := kiroProfileHeadersBase(nil)
	headers["referer"] = fmt.Sprintf("%s/?workflowID=%s", kiroProfileURL, k.profileWFID)
	return headers
}

func (k *kiroRegister) profilePost(endpoint string, payload map[string]any) map[string]any {
	rawurl := kiroProfileURL + endpoint
	k.log(fmt.Sprintf("  POST %s", rawurl))
	resp, err := k.client.postJSON(rawurl, payload, k.profileHeaders(), true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ %v", err))
		return nil
	}
	k.syncCookies()
	k.log(fmt.Sprintf("  Status: %d", resp.StatusCode))
	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		k.log(fmt.Sprintf("  ❌ %d: %s", resp.StatusCode, truncateText(resp.Text, 500)))
		return nil
	}
	d := resp.jsonMap()
	k.log(fmt.Sprintf("  Resp: %s", truncateText(marshalCompact(d), 400)))
	return d
}

// Step 1: Kiro InitiateLogin
func (k *kiroRegister) step1KiroInit() string {
	k.log("Step 1: Kiro InitiateLogin...")
	body := map[string]any{
		"idp":                 "BuilderId",
		"redirectUri":         kiroAppURL + "/signin/oauth",
		"state":               k.state,
		"codeChallenge":       k.cc,
		"codeChallengeMethod": "S256",
	}
	encoded, err := cborMarshal(body)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ CBOR 编码失败: %v", err))
		return ""
	}
	k.client.jar.set("kiro-visitor-id", k.vid, "app.kiro.dev", "/")
	headers := mergeHeaders(kiroUA(), map[string]string{
		"accept":                "application/cbor",
		"content-type":          "application/cbor",
		"smithy-protocol":       "rpc-v2-cbor",
		"origin":                kiroAppURL,
		"referer":               kiroAppURL + "/signin",
		"x-kiro-visitorid":      k.vid,
		"amz-sdk-invocation-id": uuidV4(),
		"amz-sdk-request":       "attempt=1; max=1",
		"x-amz-user-agent":      "aws-sdk-js/1.0.0 ua/2.1 os/macOS lang/js md/browser#Chromium_131 m/N,M,E",
	})
	resp, err := k.client.postRaw(kiroAppURL+"/service/KiroWebPortalService/operation/InitiateLogin", encoded, "", headers, true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ %v", err))
		return ""
	}
	if resp.StatusCode != 200 {
		k.log(fmt.Sprintf("  ❌ %d", resp.StatusCode))
		return ""
	}
	var d map[string]any
	if decoded, derr := cborUnmarshal(resp.Body); derr == nil {
		if m, ok := decoded.(map[string]any); ok {
			d = m
		}
	}
	if d == nil {
		d = resp.jsonMap()
	}
	redir := strings.TrimSpace(strVal(d["redirectUrl"]))
	if redir == "" {
		k.log(fmt.Sprintf("  ❌ 无redirectUrl: %v", d))
		return ""
	}
	k.log(fmt.Sprintf("  ✅ %s...", truncateText(redir, 100)))
	return redir
}

// Step 2: oidc -> view -> portal.sso -> wsh
func (k *kiroRegister) step2GetWsh(redirURL string) bool {
	k.log("Step 2: 重定向链...")
	resp, err := k.client.get(redirURL, kiroUA(), true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ %v", err))
		return false
	}
	viewURL := resp.URL
	k.log(fmt.Sprintf("  2a view: %s", truncateText(viewURL, 120)))
	parsed, _ := url.Parse(viewURL)
	qs := parsed.Query()
	oid := qs.Get("orchestrator_id")
	cb := qs.Get("callback_url")
	if oid == "" && parsed.Fragment != "" {
		fragment := strings.TrimLeft(parsed.Fragment, "#/?")
		if fq, ferr := url.ParseQuery(fragment); ferr == nil {
			if oid == "" {
				oid = fq.Get("orchestrator_id")
			}
			if cb == "" {
				cb = fq.Get("callback_url")
			}
		}
	}
	if oid == "" {
		k.log("  ❌ 无orchestrator_id")
		return false
	}
	k.orchestratorID = oid
	k.callbackURL = cb
	k.log(fmt.Sprintf("  ★ orchestrator_id=%s...", truncateText(oid, 60)))
	k.log(fmt.Sprintf("  ★ callback_url=%s", cb))
	vr := "https://view.awsapps.com/start/#/?callback_url=" + pythonQuote(cb, "") + "&orchestrator_id=" + oid
	pu := "https://portal.sso.us-east-1.amazonaws.com/login?directory_id=view&redirect_url=" + pythonQuote(vr, "")
	k.log("  2b portal.sso (CORS mode)...")
	r2, err := k.client.get(pu, mergeHeaders(kiroUA(), map[string]string{
		"accept": "*/*", "origin": "https://view.awsapps.com", "referer": "https://view.awsapps.com/",
		"sec-fetch-site": "cross-site", "sec-fetch-mode": "cors", "sec-fetch-dest": "empty",
	}), false)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ portal.sso: %v", err))
		return false
	}
	k.log(fmt.Sprintf("  Status: %d", r2.StatusCode))
	d := r2.jsonMap()
	redir := strVal(d["redirectUrl"])
	if csrf := strings.TrimSpace(strVal(d["csrfToken"])); csrf != "" {
		k.portalCSRFToken = csrf
		k.log(fmt.Sprintf("  ★ portal csrfToken=%s", k.portalCSRFToken))
	}
	if m := kiroWshRe.FindStringSubmatch(redir); len(m) > 1 {
		k.wsh = m[1]
		k.loginWsh = k.wsh
		k.log(fmt.Sprintf("  ✅ wsh=%s", k.wsh))
		r3, err := k.client.get(redir, mergeHeaders(kiroUA(), map[string]string{
			"accept": "text/html", "referer": "https://portal.sso.us-east-1.amazonaws.com/",
		}), true)
		if err == nil && r3 != nil {
			k.syncCookies()
		}
		k.setupSigninJSCookies()
		return true
	}
	k.log(fmt.Sprintf("  ❌ portal.sso: 无 workflowStateHandle (%s)", truncateText(redir, 120)))
	return false
}

// Step 3: signin.aws -> SIGNUP
func (k *kiroRegister) step3SigninFlow(email string) map[string]any {
	k.log("Step 3: signin.aws workflow...")
	fpI := map[string]any{"input_type": "FingerPrintRequestInput", "fingerPrint": k.genSigninFwcim()}
	usrI := map[string]any{"input_type": "UserRequestInput", "username": email}
	k.log("  3a: init (stepId='')...")
	if k.exec("", []any{fpI}, "", "", nil) == nil {
		return nil
	}
	k.log("  3b: start → get-identity-user...")
	if k.exec("start", []any{fpI}, "", "", nil) == nil {
		return nil
	}
	k.log("  3c: SIGNUP...")
	r := k.exec("get-identity-user", []any{usrI, fpI}, "", "SIGNUP", nil)
	if r == nil {
		return nil
	}
	if redir := strVal(mapVal(r["redirect"])["url"]); redir != "" {
		k.log(fmt.Sprintf("  ✅ signup redirect: %s...", truncateText(redir, 100)))
		if m := kiroWshRe.FindStringSubmatch(redir); len(m) > 1 {
			k.wsh = m[1]
		}
	}
	return r
}

// Step 4: signup -> profile.aws redirect
func (k *kiroRegister) step4SignupFlow(email string) map[string]any {
	k.log("Step 4: signup workflow...")
	fpI := map[string]any{"input_type": "FingerPrintRequestInput", "fingerPrint": k.genSigninFwcim()}
	usrI := map[string]any{"input_type": "UserRequestInput", "username": email}
	k.log("  4a: signup init...")
	if k.exec("", []any{usrI, fpI}, "/signup", "", nil) == nil {
		return nil
	}
	k.updateDirectoryCSRFWithSignup()
	k.log("  4b: signup start...")
	r := k.exec("start", []any{usrI, fpI}, "/signup", "", nil)
	if r == nil {
		return nil
	}
	redir := strVal(mapVal(r["redirect"])["url"])
	if strings.Contains(redir, "profile.aws") {
		k.log(fmt.Sprintf("  ✅ profile redirect: %s...", truncateText(redir, 100)))
		if m := kiroWFIDRe.FindStringSubmatch(redir); len(m) > 1 {
			k.profileWFID = m[1]
			k.log(fmt.Sprintf("  workflowID: %s", k.profileWFID))
		}
	}
	k.signupWsh = k.wsh
	return r
}

// Step 5: TES token
func (k *kiroRegister) step5GetTesToken() string {
	k.log("Step 5: 获取 TES token...")
	k.log("  加载 signin.aws 资源...")
	r, _ := k.client.get(kiroSigninURL+"/assets/js/app.js", mergeHeaders(kiroUA(), map[string]string{
		"accept": "*/*", "referer": fmt.Sprintf("%s/platform/%s/login", kiroSigninURL, kiroDirectoryID),
	}), true)
	if r != nil {
		k.syncCookies()
	}
	_, _ = k.client.postJSON(kiroSigninURL+"/metrics/fingerprint", map[string]any{
		"fingerprint": k.genSigninFwcim(),
	}, mergeHeaders(kiroUA(), map[string]string{
		"accept": "*/*", "content-type": "application/json", "origin": kiroSigninURL,
		"referer": fmt.Sprintf("%s/platform/%s/login", kiroSigninURL, kiroDirectoryID),
	}), true)
	resp, err := k.client.postJSON("https://vs.aws.amazon.com/token", map[string]any{}, mergeHeaders(kiroUA(), map[string]string{
		"accept": "*/*", "content-type": "application/json", "origin": kiroSigninURL,
		"referer": kiroSigninURL + "/", "sec-fetch-site": "cross-site",
		"sec-fetch-mode": "cors", "sec-fetch-dest": "empty",
	}), true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ %v", err))
		return ""
	}
	k.syncCookies()
	k.log(fmt.Sprintf("  Status: %d", resp.StatusCode))
	if resp.StatusCode == 200 {
		d := resp.jsonMap()
		token := strVal(d["token"])
		k.log(fmt.Sprintf("  ✅ awsd2c-token: %s...", truncateText(token, 60)))
		k.awsd2cToken = token
		if claims := decodeJWTPayload(token); claims != nil {
			if vid := strings.TrimSpace(strVal(claims["vid"])); vid != "" {
				k.tesVisitorID = vid
				k.log(fmt.Sprintf("  ✅ visitorId: %s", k.tesVisitorID))
			}
		}
		k.client.jar.set("awsd2c-token", token, ".aws.amazon.com", "/")
		k.client.jar.set("awsd2c-token-c", token, ".aws.amazon.com", "/")
		k.client.jar.set("awsd2c-token-c", token, "us-east-1.signin.aws", "/")
		return token
	}
	k.log(fmt.Sprintf("  ❌ %d: %s", resp.StatusCode, truncateText(resp.Text, 300)))
	return ""
}

func (k *kiroRegister) postProfileIgnoreResponse(endpoint string, payload map[string]any) {
	_, _ = k.client.postJSON(kiroProfileURL+endpoint, payload, k.profileHeaders(), true)
}

// Step 6: profile.aws page load + /api/start
func (k *kiroRegister) step6ProfileLoad() map[string]any {
	k.log("Step 6: profile.aws 页面加载...")
	if k.profileWFID == "" {
		k.log("  ❌ 无workflowID")
		return nil
	}
	k.setupProfileCookies()
	k.log("  6a: GET profile 页面...")
	resp, err := k.client.get(fmt.Sprintf("%s?workflowID=%s", kiroProfileURL, k.profileWFID), mergeHeaders(kiroUA(), map[string]string{
		"accept": "text/html", "referer": kiroSigninURL + "/",
	}), true)
	if err == nil && resp != nil {
		k.syncCookies()
		k.log(fmt.Sprintf("  页面 status: %d", resp.StatusCode))
	}
	k.profileLoadTS = time.Now()
	for _, res := range []string{"/dist/main/app_3d2790dc68bef818e50a.min.js", "/dist/main/app_f95ebcaf22d26fd182da.min.css"} {
		_, _ = k.client.get(kiroProfileURL+res, mergeHeaders(kiroUA(), map[string]string{
			"accept": "*/*", "referer": fmt.Sprintf("%s/?workflowID=%s", kiroProfileURL, k.profileWFID),
		}), true)
	}
	time.Sleep(300 * time.Millisecond)
	k.log("  6b: POST /api/get-config...")
	k.profilePost("/api/get-config", map[string]any{})
	k.log("  6c: POST /api/get-app-context...")
	k.postProfileIgnoreResponse("/api/get-app-context", map[string]any{"workflowID": k.profileWFID})
	time.Sleep(500 * time.Millisecond)
	k.log("  6d: POST /api/start...")
	r := k.profilePost("/api/start", map[string]any{
		"workflowID": k.profileWFID, "browserData": k.browserData("", "PageLoad"),
	})
	if r != nil {
		if state := strings.TrimSpace(strVal(r["workflowState"])); state != "" {
			k.profileWFState = state
			k.log(fmt.Sprintf("  ✅ workflowState: %s", k.profileWFState))
		}
	}
	return r
}
