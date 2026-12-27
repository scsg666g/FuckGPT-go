package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"fuckgpt-go/internal/core"
)

type changptConnection struct {
	ID       int
	Address  string
	Timeout  int
	AdminKey string
	Enabled  bool
}

func loadChangptConnection() changptConnection {
	conn := changptConnection{ID: 1, Address: "http://154.40.59.137:8000", Timeout: 30}
	row, err := core.QueryOne("SELECT id, address, timeout, admin_key, enabled FROM changpt2api_connection WHERE id = 1")
	if err == nil && row != nil {
		conn.Address = core.Str(row["address"])
		conn.Timeout = core.ToInt(row["timeout"], 30)
		conn.AdminKey = core.Str(row["admin_key"])
		conn.Enabled = core.ToBool(row["enabled"])
	}
	return conn
}

func (c changptConnection) publicSettings() map[string]any {
	return map[string]any{
		"address": c.Address, "timeout": c.Timeout, "has_key": c.AdminKey != "", "enabled": c.Enabled,
	}
}

func saveChangptConnection(c changptConnection) error {
	_, err := core.DB().Exec(`INSERT INTO changpt2api_connection(id, address, timeout, admin_key, enabled) VALUES(1,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET address=excluded.address, timeout=excluded.timeout, admin_key=excluded.admin_key, enabled=excluded.enabled`,
		c.Address, c.Timeout, c.AdminKey, boolToInt(c.Enabled))
	return err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// normalizeChangptAddress mirrors ConnectionForm.apply URL validation.
func normalizeChangptAddress(raw string) (string, bool) {
	text := strings.TrimSpace(raw)
	u, err := url.Parse(text)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	if strings.ContainsAny(u.Host, " \t\r\n\\") {
		return "", false
	}
	if p := u.Port(); p != "" {
		for _, ch := range p {
			if ch < '0' || ch > '9' {
				return "", false
			}
		}
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), true
}

// applyChangptForm applies a ConnectionForm body to the connection.
// Returns HTTP error on invalid input.
func applyChangptForm(conn *changptConnection, body map[string]any) *core.HTTPError {
	addressRaw := str(body["address"])
	timeout := parseInt(body["timeout"], 30)
	if timeout < 1 || timeout > 120 {
		return core.Err(http.StatusUnprocessableEntity, "timeout 须为 1 到 120 的整数")
	}
	address, ok := normalizeChangptAddress(addressRaw)
	if !ok {
		return core.Err(http.StatusBadRequest, "请输入有效的 HTTP(S) 站点根地址")
	}
	if address != conn.Address {
		conn.AdminKey = ""
	}
	conn.Address = address
	conn.Timeout = timeout
	if raw, exists := body["admin_key"]; exists && raw != nil {
		conn.AdminKey = strings.TrimSpace(str(raw))
	}
	return nil
}

func RegisterChangpt2API(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/changpt2api", func(w http.ResponseWriter, r *http.Request) {
		ok(w, loadChangptConnection().publicSettings())
	})
	mux.HandleFunc("PUT /api/changpt2api", func(w http.ResponseWriter, r *http.Request) {
		body, err := core.ReadJSONMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		conn := loadChangptConnection()
		if he := applyChangptForm(&conn, body); he != nil {
			handleErr(w, he)
			return
		}
		if err := saveChangptConnection(conn); err != nil {
			handleErr(w, err)
			return
		}
		ok(w, conn.publicSettings())
	})
	mux.HandleFunc("PUT /api/changpt2api/enabled", func(w http.ResponseWriter, r *http.Request) {
		body, err := core.ReadJSONMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		enabled, isBool := body["enabled"].(bool)
		if !isBool {
			fail(w, 422, "enabled 须为布尔值")
			return
		}
		conn := loadChangptConnection()
		conn.Enabled = enabled
		if err := saveChangptConnection(conn); err != nil {
			handleErr(w, err)
			return
		}
		ok(w, conn.publicSettings())
	})
	mux.HandleFunc("POST /api/changpt2api/test", func(w http.ResponseWriter, r *http.Request) {
		body, err := core.ReadJSONMap(r)
		if err != nil {
			handleErr(w, err)
			return
		}
		conn := loadChangptConnection()
		if len(body) > 0 {
			if _, hasAddr := body["address"]; hasAddr {
				if he := applyChangptForm(&conn, body); he != nil {
					handleErr(w, he)
					return
				}
			}
		}
		if conn.AdminKey == "" {
			ok(w, map[string]any{"ok": false, "message": "请填写该服务地址的管理员密钥"})
			return
		}
		client := &http.Client{
			Timeout: time.Duration(conn.Timeout) * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		req, rerr := http.NewRequest("POST", conn.Address+"/auth/login", bytes.NewBufferString("{}"))
		if rerr != nil {
			ok(w, map[string]any{"ok": false, "message": "无法连接服务或读取登录结果"})
			return
		}
		req.Header.Set("Authorization", "Bearer "+conn.AdminKey)
		req.Header.Set("Content-Type", "application/json")
		resp, derr := client.Do(req)
		if derr != nil {
			var urlErr *url.Error
			if errors.As(derr, &urlErr) && urlErr.Timeout() {
				ok(w, map[string]any{"ok": false, "message": "请求超时"})
				return
			}
			if ne, isNet := derr.(interface{ Timeout() bool }); isNet && ne.Timeout() {
				ok(w, map[string]any{"ok": false, "message": "请求超时"})
				return
			}
			ok(w, map[string]any{"ok": false, "message": "无法连接服务或读取登录结果"})
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			ok(w, map[string]any{"ok": false, "message": "密钥无效或缺少管理员权限"})
			return
		}
		if resp.StatusCode != 200 {
			ok(w, map[string]any{"ok": false, "message": "管理服务返回 HTTP " + itoa(resp.StatusCode)})
			return
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var identity map[string]any
		if err := json.Unmarshal(raw, &identity); err != nil {
			ok(w, map[string]any{"ok": false, "message": "无法连接服务或读取登录结果"})
			return
		}
		valid := identity["ok"] == true && str(identity["role"]) == "admin"
		message := "未验证到管理员权限"
		if valid {
			message = "管理员密钥验证成功"
		}
		ok(w, map[string]any{"ok": valid, "message": message})
	})
}

func init() {
	ExtraRegistrars = append(ExtraRegistrars, RegisterChangpt2API)
}
