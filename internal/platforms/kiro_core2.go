package platforms

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

// Step 7: send-otp
func (k *kiroRegister) step7SendOtp(email string) map[string]any {
	k.log(fmt.Sprintf("Step 7: send-otp to %s...", email))
	payload := map[string]any{
		"workflowState": k.profileWFState,
		"email":         email,
		"browserData":   k.browserData("EMAIL_COLLECTION", "PageSubmit"),
	}
	return k.profilePost("/api/send-otp", payload)
}

// Step 8: create-identity
func (k *kiroRegister) step8CreateIdentity(otp, email, fullName string) map[string]any {
	k.log("Step 8: create-identity...")
	payload := map[string]any{
		"workflowState": k.profileWFState,
		"userData":      map[string]any{"email": email, "fullName": fullName},
		"otpCode":       otp,
		"browserData":   k.browserData("EMAIL_VERIFICATION", "EmailVerification"),
	}
	r := k.profilePost("/api/create-identity", payload)
	if r == nil {
		return nil
	}
	regCode := strings.TrimSpace(strVal(r["registrationCode"]))
	signInState := strings.TrimSpace(strVal(r["signInState"]))
	if regCode == "" || signInState == "" {
		k.log("  ❌ 缺少 registrationCode 或 signInState")
		return nil
	}
	k.log(fmt.Sprintf("  ✅ registrationCode: %s...", truncateText(regCode, 40)))
	if padded := signInState + strings.Repeat("=", (4-len(signInState)%4)%4); len(padded) > 0 {
		if decoded, derr := base64.StdEncoding.DecodeString(padded); derr == nil {
			k.log(fmt.Sprintf("  signInState decoded: %s", truncateText(string(decoded), 200)))
		}
	}
	return r
}

// Step 9: signup execute (registrationCode -> get-new-password)
func (k *kiroRegister) step9SignupRegistration(regCode, signInState string) map[string]any {
	k.log("Step 9: signup with registrationCode...")
	k.setupSigninJSCookies()
	k.client.jar.delete("awsccc", "us-east-1.signin.aws", "/")
	awsccc := fmt.Sprintf(`{"e":1,"p":1,"f":1,"a":1,"i":"%s","v":"1"}`, uuidV4())
	k.client.jar.set("awsccc", base64.StdEncoding.EncodeToString([]byte(awsccc)), "us-east-1.signin.aws", "/")
	signupURL := fmt.Sprintf("%s/platform/%s/signup?registrationCode=%s&state=%s",
		kiroSigninURL, kiroDirectoryID, url.QueryEscape(regCode), url.QueryEscape(signInState))
	k.log(fmt.Sprintf("  9a: GET %s...", truncateText(signupURL, 100)))
	resp, err := k.client.get(signupURL, mergeHeaders(kiroUA(), map[string]string{
		"accept": "text/html", "referer": kiroProfileURL + "/",
	}), true)
	if err == nil && resp != nil {
		k.syncCookies()
		k.log(fmt.Sprintf("  Status: %d", resp.StatusCode))
	}
	_, _ = k.client.get(kiroSigninURL+"/assets/js/app.js", mergeHeaders(kiroUA(), map[string]string{"accept": "*/*", "referer": signupURL}), true)
	_, _ = k.client.get(kiroSigninURL+"/assets/css/app.css", mergeHeaders(kiroUA(), map[string]string{"accept": "text/css", "referer": signupURL}), true)
	_, _ = k.client.get(kiroSigninURL+"/platform/config?directoryId=", mergeHeaders(kiroUA(), map[string]string{"accept": "*/*", "referer": signupURL}), true)
	time.Sleep(500 * time.Millisecond)
	reqID := uuidV4()
	fwcim := k.genSigninFwcim()
	fpI := map[string]any{"input_type": "FingerPrintRequestInput", "fingerPrint": fwcim}
	regI := map[string]any{
		"input_type":       "UserRegistrationRequestInput",
		"registrationCode": regCode,
		"state":            signInState,
	}
	k.log("  9b: POST signup/api/execute (registrationCode)...")
	execURL := fmt.Sprintf("%s/platform/%s/signup/api/execute", kiroSigninURL, kiroDirectoryID)
	body := map[string]any{
		"stepId": "", "state": signInState,
		"inputs": []any{regI, fpI}, "requestId": reqID,
	}
	h := mergeHeaders(kiroUA(), map[string]string{
		"accept":       "application/json, text/plain, */*",
		"content-type": "application/json; charset=UTF-8",
		"origin":       kiroSigninURL, "x-amzn-requestid": reqID,
		"x-amz-date": time.Now().UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT"),
		"referer":    signupURL, "sec-fetch-site": "same-origin",
		"sec-fetch-mode": "cors", "sec-fetch-dest": "empty",
		"sec-gpc": "1", "priority": "u=1, i",
	})
	k.log(fmt.Sprintf("  POST %s", execURL))
	resp, err = k.client.postJSON(execURL, body, h, true)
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
	k.log(fmt.Sprintf("  → sid=%s wsh=%s", strVal(d["stepId"]), truncateText(strVal(d["workflowStateHandle"]), 40)))
	k.log(fmt.Sprintf("  Resp: %s", truncateText(marshalCompact(d), 400)))
	if strVal(d["stepId"]) != "get-new-password-for-password-creation" {
		k.log(fmt.Sprintf("  ❌ 预期 get-new-password, 实际 %s", strVal(d["stepId"])))
		return nil
	}
	k.log("  ✅ 进入密码设置步骤")
	k.signupRegURL = signupURL
	return d
}

// Step 10: set password (JWE encrypted)
func (k *kiroRegister) step10SetPassword(pwd, email string, step9Resp map[string]any) map[string]any {
	k.log("Step 10: 设置密码 (JWE加密)...")
	wsh := strVal(step9Resp["workflowStateHandle"])
	encCtx := mapVal(mapVal(step9Resp["workflowResponseData"])["encryptionContextResponse"])
	pubKey := mapVal(encCtx["publicKey"])
	if len(pubKey) == 0 {
		k.log("  ❌ 无公钥, 无法加密密码")
		return nil
	}
	k.log(fmt.Sprintf("  公钥 kid: %s", strVal(pubKey["kid"])))
	// Clean duplicate dot-domain signin.aws cookies
	for _, ck := range k.client.jar.list() {
		if !ck.HostOnly && strings.Contains(ck.Domain, "signin.aws") {
			k.client.jar.delete(ck.Name, ck.Domain, ck.Path)
		}
	}
	fwcim := k.genSigninFwcim()
	fpI := map[string]any{"input_type": "FingerPrintRequestInput", "fingerPrint": fwcim}
	evtLoad := map[string]any{
		"inputs": []any{
			map[string]any{
				"input_type":  "UserEventRequestInput",
				"directoryId": kiroDirectoryID,
				"userName":    email,
				"userEvents": []any{map[string]any{
					"input_type": "UserEvent", "eventType": "PAGE_LOAD", "pageName": "CREDENTIAL_COLLECTION",
				}},
			},
			fpI,
		},
		"requestId": uuidV4(),
	}
	referer := k.signupRegURL
	if referer == "" {
		referer = fmt.Sprintf("%s/platform/%s/signup", kiroSigninURL, kiroDirectoryID)
	}
	seH := mergeHeaders(kiroUA(), map[string]string{
		"accept":       "application/json, text/plain, */*",
		"content-type": "application/json; charset=UTF-8",
		"origin":       kiroSigninURL, "x-amzn-requestid": strVal(evtLoad["requestId"]),
		"x-amz-date": time.Now().UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT"),
		"referer":    referer, "sec-fetch-site": "same-origin",
		"sec-fetch-mode": "cors", "sec-fetch-dest": "empty",
	})
	k.log("  10a: send-event (PAGE_LOAD CREDENTIAL_COLLECTION)...")
	_, _ = k.client.postJSON(kiroSigninURL+"/platform/user-event/send-event", evtLoad, seH, true)
	fwcim2 := k.genSigninFwcim()
	_, _ = k.client.postRaw(kiroSigninURL+"/metrics/fingerprint",
		[]byte("name=IsFingerprintGenerated:Success&value="+fwcim2),
		"application/x-www-form-urlencoded",
		mergeHeaders(kiroUA(), map[string]string{
			"accept": "*/*", "origin": kiroSigninURL, "referer": referer,
		}), true)
	jwePassword, err := encryptPasswordJWE(pwd, pubKey)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ JWE 加密失败: %v", err))
		return nil
	}
	k.log(fmt.Sprintf("  ✅ JWE 加密完成, 长度=%d", len(jwePassword)))
	reqID := uuidV4()
	fpI2 := map[string]any{"input_type": "FingerPrintRequestInput", "fingerPrint": k.genSigninFwcim()}
	pwdI := map[string]any{
		"input_type": "PasswordRequestInput", "password": jwePassword,
		"successfullyEncrypted": "SUCCESSFUL", "errorLog": nil,
	}
	usrI := map[string]any{"input_type": "UserRequestInput", "username": email}
	evtI := map[string]any{
		"input_type": "UserEventRequestInput", "directoryId": kiroDirectoryID, "userName": email,
		"userEvents": []any{map[string]any{
			"input_type": "UserEvent", "eventType": "PAGE_SUBMIT",
			"pageName": "CREDENTIAL_COLLECTION", "timeSpentOnPage": randIntRange(8000, 25000),
		}},
	}
	execURL := fmt.Sprintf("%s/platform/%s/signup/api/execute", kiroSigninURL, kiroDirectoryID)
	body := map[string]any{
		"stepId":              "get-new-password-for-password-creation",
		"workflowStateHandle": wsh,
		"actionId":            "SUBMIT",
		"inputs":              []any{pwdI, evtI, usrI, fpI2},
		"visitorId":           k.tesVisitorID,
		"requestId":           reqID,
	}
	h := mergeHeaders(kiroUA(), map[string]string{
		"accept":       "application/json, text/plain, */*",
		"content-type": "application/json; charset=UTF-8",
		"origin":       kiroSigninURL, "x-amzn-requestid": reqID,
		"x-amz-date": time.Now().UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT"),
		"referer":    referer, "sec-fetch-site": "same-origin",
		"sec-fetch-mode": "cors", "sec-fetch-dest": "empty",
		"sec-gpc": "1", "priority": "u=1, i",
	})
	k.client.jar.removeDomainCookies("signin.aws")
	k.log(fmt.Sprintf("  10b: POST %s", execURL))
	resp, err := k.client.postJSON(execURL, body, h, true)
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
	k.log(fmt.Sprintf("  → sid=%s", strVal(d["stepId"])))
	k.log(fmt.Sprintf("  Resp: %s", truncateText(marshalCompact(d), 400)))
	if strVal(d["stepId"]) != "end-of-user-registration-success" {
		k.log("  ❌ 预期 end-of-user-registration-success")
		return nil
	}
	if redirURL := strVal(mapVal(d["redirect"])["url"]); redirURL != "" {
		if m := kiroResultHRe.FindStringSubmatch(redirURL); len(m) > 1 {
			k.workflowResultHandle = m[1]
			k.log(fmt.Sprintf("  ★ workflowResultHandle=%s", k.workflowResultHandle))
		}
	}
	k.log("  ✅ 密码设置成功, 注册完成!")
	return d
}

// Step 11: final login
func (k *kiroRegister) step11FinalLogin(email string, step10Resp map[string]any) map[string]any {
	k.log("Step 11: 最终登录...")
	redir := strVal(mapVal(step10Resp["redirect"])["url"])
	if redir == "" {
		k.log("  ❌ 无 redirect URL")
		return nil
	}
	k.log(fmt.Sprintf("  redirect: %s...", truncateText(redir, 120)))
	parsed, _ := url.Parse(redir)
	qs := parsed.Query()
	loginWsh := qs.Get("workflowStateHandle")
	state := qs.Get("state")
	wfResult := qs.Get("workflowResultHandle")
	if loginWsh == "" || state == "" || wfResult == "" {
		k.log("  ❌ redirect 参数不完整")
		return nil
	}
	fpI := map[string]any{"input_type": "FingerPrintRequestInput", "fingerPrint": k.genSigninFwcim()}
	usrI := map[string]any{"input_type": "UserRequestInput", "username": email}
	execURL := fmt.Sprintf("%s/platform/%s/api/execute", kiroSigninURL, kiroDirectoryID)
	body := map[string]any{
		"stepId": "", "workflowStateHandle": loginWsh,
		"workflowResultHandle": wfResult, "state": state,
		"inputs": []any{usrI, fpI}, "visitorId": k.tesVisitorID,
		"requestId": uuidV4(),
	}
	h := mergeHeaders(kiroUA(), map[string]string{
		"accept": "application/json", "content-type": "application/json",
		"origin":  kiroSigninURL,
		"referer": fmt.Sprintf("%s/platform/%s/login", kiroSigninURL, kiroDirectoryID),
	})
	k.log(fmt.Sprintf("  POST %s", execURL))
	resp, err := k.client.postJSON(execURL, body, h, true)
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
	k.log(fmt.Sprintf("  → sid=%s", strVal(d["stepId"])))
	if strVal(d["stepId"]) == "end-of-workflow-success" {
		k.log("  ✅ 登录成功! workflow 完成!")
		if redir11 := strVal(mapVal(d["redirect"])["url"]); redir11 != "" {
			parsed11, _ := url.Parse(redir11)
			qs11 := parsed11.Query()
			if s11 := qs11.Get("state"); s11 != "" {
				k.step11State = s11
				k.log(fmt.Sprintf("  ★ step11 state=%s...", truncateText(s11, 60)))
			}
			if wrh11 := qs11.Get("workflowResultHandle"); wrh11 != "" {
				k.workflowResultHandle = wrh11
				k.log(fmt.Sprintf("  ★ step11 workflowResultHandle=%s (覆盖 step10 的值)", wrh11))
			}
		}
	} else {
		k.log(fmt.Sprintf("  ⚠️ stepId=%s, 可能需要额外步骤", strVal(d["stepId"])))
	}
	return d
}

// Step 12: OIDC Auth Code Flow -> accessToken + sessionToken
func (k *kiroRegister) step12GetTokens() map[string]any {
	oidc := kiroOIDCEndpoint
	portal := kiroPortalBase
	k.log("Step 12: OIDC Auth Code Flow → 获取 tokens...")
	if k.portalCSRFToken == "" {
		k.log("  ❌ 缺少 portal csrfToken (step 2)")
		return nil
	}
	if k.workflowResultHandle == "" {
		k.log("  ❌ 缺少 workflowResultHandle (step 10)")
		return nil
	}
	if k.step11State == "" {
		k.log("  ❌ 缺少 step11 state")
		return nil
	}
	k.log("  12a: POST portal.sso/auth/sso-token...")
	ssoH := mergeHeaders(kiroUA(), map[string]string{
		"accept":               "application/json, text/plain, */*",
		"content-type":         "application/x-www-form-urlencoded",
		"x-amz-sso-csrf-token": k.portalCSRFToken,
		"origin":               "https://view.awsapps.com", "referer": "https://view.awsapps.com/",
		"sec-fetch-site": "cross-site", "sec-fetch-mode": "cors", "sec-fetch-dest": "empty",
	})
	ssoBody := url.Values{}
	ssoBody.Set("authCode", k.workflowResultHandle)
	ssoBody.Set("state", k.step11State)
	ssoBody.Set("orgId", "view")
	resp, err := k.client.postForm(portal+"/auth/sso-token", ssoBody, ssoH, true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ sso-token 异常: %v", err))
		return nil
	}
	k.log(fmt.Sprintf("  Status: %d", resp.StatusCode))
	if resp.StatusCode != 200 {
		k.log(fmt.Sprintf("  ❌ sso-token 失败: %d %s", resp.StatusCode, truncateText(resp.Text, 500)))
		return nil
	}
	ssoResp := resp.jsonMap()
	bearerToken := strVal(ssoResp["token"])
	ssoRedirect := strVal(ssoResp["redirectUrl"])
	if bearerToken == "" {
		k.log(fmt.Sprintf("  ❌ 无 bearer token: %s", truncateText(marshalCompact(ssoResp), 300)))
		return nil
	}
	k.log(fmt.Sprintf("  ✅ bearer token (sessionToken)=%s...", truncateText(bearerToken, 60)))
	k.log(fmt.Sprintf("  redirectUrl=%s...", truncateText(ssoRedirect, 120)))
	if strings.Contains(ssoRedirect, "view.awsapps.com") {
		cleanRedir := ssoRedirect
		if idx := strings.Index(cleanRedir, "#"); idx >= 0 {
			cleanRedir = cleanRedir[:idx]
		}
		k.log("  12a2: GET view.awsapps.com (建立 SSO session)...")
		r2, _ := k.client.get(cleanRedir, mergeHeaders(kiroUA(), map[string]string{
			"accept": "text/html", "referer": "https://us-east-1.signin.aws/",
		}), true)
		if r2 != nil {
			k.log(fmt.Sprintf("  view.awsapps status: %d", r2.StatusCode))
		}
	}
	orchID := k.orchestratorID
	if ssoRedirect != "" {
		if parsed, perr := url.Parse(ssoRedirect); perr == nil {
			newOrch := parsed.Query().Get("orchestrator_id")
			if newOrch == "" && parsed.Fragment != "" {
				if fq, ferr := url.ParseQuery(strings.TrimLeft(parsed.Fragment, "#/?")); ferr == nil {
					newOrch = fq.Get("orchestrator_id")
				}
			}
			if newOrch != "" {
				orchID = newOrch
				k.log(fmt.Sprintf("  ★ 更新 orchestrator_id=%s...", truncateText(orchID, 60)))
			}
		}
	}
	k.log("  12b: GET portal.sso/token/whoAmI...")
	_, _ = k.client.get(portal+"/token/whoAmI", mergeHeaders(kiroUA(), map[string]string{
		"accept":        "application/json, text/plain, */*",
		"authorization": "Bearer " + bearerToken,
		"origin":        "https://view.awsapps.com", "referer": "https://view.awsapps.com/",
		"sec-fetch-site": "cross-site", "sec-fetch-mode": "cors", "sec-fetch-dest": "empty",
	}), true)
	k.log("  12c: POST oidc/authentication_result...")
	authResultH := mergeHeaders(kiroUA(), map[string]string{
		"accept": "application/json", "content-type": "application/json",
		"x-amz-sso_bearer_token": bearerToken, "x-amz-sso-bearer-token": bearerToken,
		"origin": "https://view.awsapps.com", "referer": "https://view.awsapps.com/",
		"sec-fetch-site": "cross-site", "sec-fetch-mode": "cors", "sec-fetch-dest": "empty",
	})
	resp, err = k.client.postJSON(oidc+"/authentication_result", map[string]any{"orchestrator_id": orchID}, authResultH, true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ authentication_result 异常: %v", err))
		return nil
	}
	k.log(fmt.Sprintf("  Status: %d", resp.StatusCode))
	if resp.StatusCode != 200 {
		k.log(fmt.Sprintf("  ❌ authentication_result 失败: %d %s", resp.StatusCode, truncateText(resp.Text, 500)))
		return nil
	}
	authLocation := strVal(resp.jsonMap()["location"])
	if authLocation == "" {
		k.log(fmt.Sprintf("  ❌ 无 location: %s", truncateText(resp.Text, 300)))
		return nil
	}
	k.log(fmt.Sprintf("  ✅ location=%s...", truncateText(authLocation, 120)))
	k.log("  12d: GET authorize (follow redirect → code)...")
	r, err := k.client.get(authLocation, mergeHeaders(kiroUA(), map[string]string{
		"accept": "text/html", "referer": "https://view.awsapps.com/",
	}), false)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ authorize 异常: %v", err))
		return nil
	}
	k.log(fmt.Sprintf("  Status: %d", r.StatusCode))
	redirectLoc := firstNonEmptyStr(r.header("location"), r.header("Location"))
	if redirectLoc == "" {
		k.log(fmt.Sprintf("  ❌ 无 redirect location, status=%d", r.StatusCode))
		return nil
	}
	k.log(fmt.Sprintf("  ✅ redirect → %s...", truncateText(redirectLoc, 150)))
	parsedLoc, _ := url.Parse(redirectLoc)
	qsLoc := parsedLoc.Query()
	authCode := qsLoc.Get("code")
	redirectState := qsLoc.Get("state")
	if authCode == "" {
		k.log("  ❌ redirect URL 中无 code 参数")
		return nil
	}
	if redirectState == "" {
		k.log("  ⚠️ redirect URL 中无 state 参数, 回退到 self.state")
		redirectState = k.state
	}
	k.log("  12e: POST ExchangeToken (CBOR)...")
	exchangeBody, err := cborMarshal(map[string]any{
		"code": authCode, "codeVerifier": k.cv, "idp": "BuilderId",
		"redirectUri": kiroAppURL + "/signin/oauth", "state": redirectState,
	})
	if err != nil {
		k.log(fmt.Sprintf("  ❌ CBOR 编码失败: %v", err))
		return nil
	}
	exchangeH := mergeHeaders(kiroUA(), map[string]string{
		"accept": "application/cbor", "content-type": "application/cbor",
		"smithy-protocol": "rpc-v2-cbor", "origin": kiroAppURL, "referer": kiroAppURL + "/signin",
		"x-kiro-visitorid": k.vid, "amz-sdk-invocation-id": uuidV4(), "amz-sdk-request": "attempt=1; max=1",
		"x-amz-user-agent": "aws-sdk-js/1.0.0 ua/2.1 os/macOS lang/js md/browser#Chromium_131 m/N,M,E",
	})
	resp, err = k.client.postRaw(kiroAppURL+"/service/KiroWebPortalService/operation/ExchangeToken", exchangeBody, "", exchangeH, true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ ExchangeToken 异常: %v", err))
		return nil
	}
	k.log(fmt.Sprintf("  Status: %d", resp.StatusCode))
	if resp.StatusCode != 200 {
		k.log(fmt.Sprintf("  ❌ ExchangeToken 失败: %d %s", resp.StatusCode, truncateText(resp.Text, 500)))
		return nil
	}
	decoded, derr := cborUnmarshal(resp.Body)
	if derr != nil {
		k.log(fmt.Sprintf("  ❌ CBOR 解析失败: %v", derr))
		return nil
	}
	respData := mapVal(decoded)
	accessToken := strVal(respData["accessToken"])
	kiroCSRF := strVal(respData["csrfToken"])
	expiresIn := core.ToInt(respData["expiresIn"], 0)
	if accessToken == "" {
		k.log(fmt.Sprintf("  ❌ 无 accessToken: %v", respData))
		return nil
	}
	k.log(fmt.Sprintf("  ✅ accessToken=%s...", truncateText(accessToken, 60)))
	k.log(fmt.Sprintf("  ✅ csrfToken=%s...", truncateText(kiroCSRF, 30)))
	k.log(fmt.Sprintf("  expiresIn=%d", expiresIn))
	return map[string]any{
		"accessToken": accessToken, "sessionToken": bearerToken,
		"csrfToken": kiroCSRF, "expiresIn": expiresIn,
	}
}

// Step 12f: OIDC Device Authorization Flow -> refreshToken
func (k *kiroRegister) step12fDeviceAuth(bearerToken string) map[string]any {
	oidc := kiroOIDCEndpoint
	portal := kiroPortalBase
	k.log("Step 12f: OIDC Device Auth → refreshToken...")
	k.log("  12f: POST oidc/client/register...")
	regH := map[string]string{
		"content-type":          "application/json",
		"user-agent":            "aws-sdk-rust/1.3.9 os/windows lang/rust/1.87.0",
		"x-amz-user-agent":      "aws-sdk-rust/1.3.9 ua/2.1 api/ssooidc/1.88.0 os/windows lang/rust/1.87.0 m/E app/AmazonQ-For-CLI",
		"amz-sdk-request":       "attempt=1; max=3",
		"amz-sdk-invocation-id": uuidV4(),
	}
	regBody := map[string]any{
		"clientName": "Amazon Q Developer for command line",
		"clientType": "public",
		"scopes":     []any{"codewhisperer:completions", "codewhisperer:analysis", "codewhisperer:conversations"},
		"grantTypes": []any{"urn:ietf:params:oauth:grant-type:device_code", "refresh_token"},
		"issuerUrl":  "https://identitycenter.amazonaws.com/ssoins-722374e5d5e7e3e0",
	}
	resp, err := k.client.postJSON(oidc+"/client/register", regBody, regH, true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ client/register 异常: %v", err))
		return nil
	}
	k.log(fmt.Sprintf("  Status: %d", resp.StatusCode))
	if resp.StatusCode != 200 {
		k.log(fmt.Sprintf("  ❌ client/register 失败: %s", truncateText(resp.Text, 300)))
		return nil
	}
	regResp := resp.jsonMap()
	clientID := strVal(regResp["clientId"])
	clientSecret := strVal(regResp["clientSecret"])
	if clientID == "" || clientSecret == "" {
		k.log("  ❌ 无 clientId/clientSecret")
		return nil
	}
	k.log(fmt.Sprintf("  ✅ clientId=%s...", truncateText(clientID, 40)))
	k.log("  12g: POST oidc/device_authorization...")
	daH := mergeHeaders(regH, map[string]string{"amz-sdk-invocation-id": uuidV4()})
	daBody := map[string]any{
		"clientId": clientID, "clientSecret": clientSecret,
		"startUrl": "https://view.awsapps.com/start",
	}
	resp, err = k.client.postJSON(oidc+"/device_authorization", daBody, daH, true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ device_authorization 异常: %v", err))
		return nil
	}
	k.log(fmt.Sprintf("  Status: %d", resp.StatusCode))
	if resp.StatusCode != 200 {
		k.log(fmt.Sprintf("  ❌ device_authorization 失败: %s", truncateText(resp.Text, 300)))
		return nil
	}
	daResp := resp.jsonMap()
	deviceCode := strVal(daResp["deviceCode"])
	userCode := strVal(daResp["userCode"])
	interval := core.ToInt(daResp["interval"], 1)
	verificationURI := strVal(daResp["verificationUriComplete"])
	if deviceCode == "" || userCode == "" {
		k.log("  ❌ 无 deviceCode/userCode")
		return nil
	}
	k.log(fmt.Sprintf("  ✅ userCode=%s", userCode))
	k.log(fmt.Sprintf("  ✅ verificationUri=%s...", truncateText(verificationURI, 100)))
	k.log("  12h: 设备授权确认 (直接调用 oidc.amazonaws.com)...")
	oidcH := mergeHeaders(kiroUA(), map[string]string{
		"accept":       "application/json, text/plain, */*",
		"content-type": "application/json",
		"origin":       "https://view.awsapps.com", "referer": "https://view.awsapps.com/",
		"sec-fetch-site": "cross-site", "sec-fetch-mode": "cors", "sec-fetch-dest": "empty",
	})
	k.log(fmt.Sprintf("  12h-1: POST accept_user_code (userCode=%s)...", userCode))
	resp, err = k.client.postJSON(oidc+"/device_authorization/accept_user_code", map[string]any{
		"userCode": userCode, "userSessionId": bearerToken,
	}, oidcH, true)
	if err != nil {
		k.log(fmt.Sprintf("  ❌ accept_user_code 异常: %v", err))
		return nil
	}
	k.log(fmt.Sprintf("  Status: %d %s", resp.StatusCode, truncateText(resp.Text, 300)))
	if resp.StatusCode != 200 {
		k.log("  ❌ accept_user_code 失败")
		return nil
	}
	acceptResp := resp.jsonMap()
	deviceContext := mapVal(acceptResp["deviceContext"])
	dcID := strVal(deviceContext["deviceContextId"])
	dcClientID := firstNonEmptyStr(deviceContext["clientId"], clientID)
	dcClientType := firstNonEmptyStr(deviceContext["clientType"], "public")
	k.log(fmt.Sprintf("  ✅ deviceContextId=%s...", truncateText(dcID, 60)))
	k.log("  12h-2: POST portal.sso/session/device...")
	resp, err = k.client.postJSON(portal+"/session/device", map[string]any{}, mergeHeaders(kiroUA(), map[string]string{
		"accept":       "application/json, text/plain, */*",
		"content-type": "application/json", "authorization": "Bearer " + bearerToken,
		"origin": "https://view.awsapps.com", "referer": "https://view.awsapps.com/",
		"sec-fetch-site": "cross-site", "sec-fetch-mode": "cors",
	}), true)
	deviceToken := bearerToken
	if err == nil && resp != nil {
		k.log(fmt.Sprintf("  Status: %d %s", resp.StatusCode, truncateText(resp.Text, 300)))
		if resp.StatusCode == 200 {
			deviceToken = firstNonEmptyStr(resp.jsonMap()["token"], bearerToken)
		}
	}
	k.log(fmt.Sprintf("  ✅ device_token=%s...", truncateText(deviceToken, 60)))
	k.log("  12h-3: POST consent_details...")
	resp, err = k.client.postJSON(oidc+"/consent_details", map[string]any{
		"deviceContextId": dcID, "clientId": dcClientID,
		"clientType": dcClientType, "userSessionId": deviceToken,
	}, oidcH, true)
	if err == nil && resp != nil {
		k.log(fmt.Sprintf("  Status: %d %s", resp.StatusCode, truncateText(resp.Text, 300)))
	}
	k.log("  12h-4: POST associate_token...")
	resp, err = k.client.postJSON(oidc+"/device_authorization/associate_token", map[string]any{
		"deviceContext": map[string]any{
			"deviceContextId": dcID, "clientId": dcClientID, "clientType": dcClientType,
		},
		"userSessionId": deviceToken,
	}, oidcH, true)
	if err == nil && resp != nil {
		k.log(fmt.Sprintf("  Status: %d %s", resp.StatusCode, truncateText(resp.Text, 300)))
		if resp.StatusCode != 200 && resp.StatusCode != 204 {
			k.log("  ❌ associate_token 失败")
			return nil
		}
	} else {
		k.log(fmt.Sprintf("  ❌ associate_token 异常: %v", err))
		return nil
	}
	k.log("  ✅ associate_token 完成")
	k.log("  12i: POST oidc/token (轮询获取 refreshToken)...")
	tokenH := mergeHeaders(regH, map[string]string{"amz-sdk-invocation-id": uuidV4()})
	tokenBody := map[string]any{
		"clientId": clientID, "clientSecret": clientSecret,
		"deviceCode": deviceCode, "grantType": "urn:ietf:params:oauth:grant-type:device_code",
	}
	pollStart := time.Now()
	pollTimeout := 60 * time.Second
	pollInterval := interval
	if pollInterval < 1 {
		pollInterval = 1
	}
	var oidcToken map[string]any
	for time.Since(pollStart) < pollTimeout {
		resp, err = k.client.postJSON(oidc+"/token", tokenBody, tokenH, true)
		if err == nil && resp != nil {
			if resp.StatusCode == 200 {
				oidcToken = resp.jsonMap()
				break
			}
			errPayload := resp.jsonMap()
			errCode := strVal(errPayload["error"])
			if errCode == "authorization_pending" {
				k.log("  轮询中... (authorization_pending)")
			} else if errCode == "slow_down" {
				pollInterval++
				if pollInterval > 10 {
					pollInterval = 10
				}
				k.log(fmt.Sprintf("  slow_down, interval=%ds", pollInterval))
			} else {
				k.log(fmt.Sprintf("  ❌ token 错误: %s - %s", errCode, strVal(errPayload["error_description"])))
				return nil
			}
		} else if err != nil {
			k.log(fmt.Sprintf("  ❌ token 响应异常: %v", err))
			return nil
		}
		time.Sleep(time.Duration(pollInterval) * time.Second)
	}
	if oidcToken == nil {
		k.log("  ❌ token 轮询超时")
		return nil
	}
	oidcAccess := strVal(oidcToken["accessToken"])
	refreshToken := strVal(oidcToken["refreshToken"])
	k.log(fmt.Sprintf("  ✅ OIDC accessToken=%s...", truncateText(oidcAccess, 60)))
	k.log(fmt.Sprintf("  ✅ refreshToken=%s...", truncateText(refreshToken, 60)))
	return map[string]any{
		"clientId": clientID, "clientSecret": clientSecret,
		"accessToken": oidcAccess, "refreshToken": refreshToken,
	}
}

// kiroProtocolRegister ports platforms/kiro/protocol_mailbox.py worker.
func kiroProtocolRegister(ctx *registerContext) (map[string]any, error) {
	email := strings.TrimSpace(ctx.Email)
	if email == "" {
		return nil, fmt.Errorf("Kiro 注册流程依赖 mailbox provider，当前未获取到邮箱账号")
	}
	password := ctx.Password
	if password == "" {
		password = generateKiroPassword()
	}
	if ctx.PasswordProvided {
		ctx.log(fmt.Sprintf("  使用传入密码: %s", password))
	} else {
		ctx.log(fmt.Sprintf("  自动生成密码: %s", password))
	}
	ctx.log(fmt.Sprintf("========== 开始注册: %s ==========", email))
	tag := "KIRO"
	if v := ctx.extraString("kiro_tag", ""); v != "" {
		tag = v
	}
	client := newKiroRegister(ctx.Proxy, tag, ctx.log)
	name := ctx.extraString("name", "Kiro User")
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	redir := client.step1KiroInit()
	if redir == "" {
		return nil, fmt.Errorf("InitiateLogin failed")
	}
	if err := ctx.raiseIfCancelled(); err != nil {
		return nil, err
	}
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	if !client.step2GetWsh(redir) {
		return nil, fmt.Errorf("获取wsh失败")
	}
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	if client.step3SigninFlow(email) == nil {
		return nil, fmt.Errorf("signin flow失败")
	}
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	if client.step4SignupFlow(email) == nil {
		return nil, fmt.Errorf("signup flow失败")
	}
	if client.profileWFID == "" {
		return nil, fmt.Errorf("未获取到workflowID")
	}
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	if tes := client.step5GetTesToken(); tes == "" {
		ctx.log("  ⚠️ TES token获取失败, 继续...")
	}
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	if client.step6ProfileLoad() == nil {
		return nil, fmt.Errorf("profile start失败")
	}
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	if client.step7SendOtp(email) == nil {
		return nil, fmt.Errorf("send OTP失败")
	}
	if err := ctx.raiseIfCancelled(); err != nil {
		return nil, err
	}
	ctx.log("  自动获取验证码...")
	otp, err := ctx.OTP()
	if err != nil {
		return nil, err
	}
	otp = strings.TrimSpace(otp)
	if otp == "" {
		return nil, fmt.Errorf("未获取到验证码")
	}
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	identity := client.step8CreateIdentity(otp, email, name)
	if identity == nil {
		return nil, fmt.Errorf("create-identity失败")
	}
	regCode := strVal(identity["registrationCode"])
	signInState := strVal(identity["signInState"])
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	signupRegistration := client.step9SignupRegistration(regCode, signInState)
	if signupRegistration == nil {
		return nil, fmt.Errorf("signup registration失败")
	}
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	passwordState := client.step10SetPassword(password, email, signupRegistration)
	if passwordState == nil {
		return nil, fmt.Errorf("设置密码失败")
	}
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	if loginResult := client.step11FinalLogin(email, passwordState); loginResult == nil {
		ctx.log("  ⚠️ 最终登录步骤失败, 但账号可能已创建成功")
	}
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	tokens := client.step12GetTokens()
	if tokens == nil {
		ctx.log("🎉 注册完成! (但 token 获取失败, 账号可用)")
		return map[string]any{"email": email, "password": password, "name": name}, nil
	}
	bearerToken := strVal(tokens["sessionToken"])
	if err := registerStepDelay(ctx); err != nil {
		return nil, err
	}
	deviceTokens := client.step12fDeviceAuth(bearerToken)
	if deviceTokens != nil {
		ctx.log("🎉 注册完成! (含 accessToken + sessionToken + refreshToken)")
		return map[string]any{
			"email": email, "password": password, "name": name,
			"accessToken": tokens["accessToken"], "sessionToken": tokens["sessionToken"],
			"clientId": deviceTokens["clientId"], "clientSecret": deviceTokens["clientSecret"],
			"refreshToken": deviceTokens["refreshToken"],
		}, nil
	}
	ctx.log("🎉 注册完成! (含 accessToken + sessionToken, 但 refreshToken 获取失败)")
	return map[string]any{
		"email": email, "password": password, "name": name,
		"accessToken": tokens["accessToken"], "sessionToken": tokens["sessionToken"],
	}, nil
}
