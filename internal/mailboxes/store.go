package mailboxes

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/providers"
)

var storeLock sync.RWMutex

// AccountsFilePath mirrors core.mailbox_store.MAILBOX_ACCOUNTS_FILE.
func AccountsFilePath() string {
	return filepath.Join(core.ProjectRoot(), "data", "mailbox_accounts.json")
}

// AddressesFilePath mirrors MAILBOX_ADDRESSES_FILE.
func AddressesFilePath() string {
	return filepath.Join(core.ProjectRoot(), "data", "mailbox_addresses.json")
}

// LinksFilePath mirrors ACCOUNT_MAILBOX_LINKS_FILE.
func LinksFilePath() string {
	return filepath.Join(core.ProjectRoot(), "data", "account_mailbox_links.json")
}

func accountsFilePath() string  { return AccountsFilePath() }
func addressesFilePath() string { return AddressesFilePath() }
func linksFilePath() string     { return LinksFilePath() }

// StorePaths mirrors api/mailboxes.py _paths().
func StorePaths() map[string]any {
	return map[string]any{
		"accounts":  AccountsFilePath(),
		"addresses": AddressesFilePath(),
		"links":     LinksFilePath(),
	}
}

func nowStoreISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}

func newStoreID(prefix string) string { return prefix + "_" + uuidHex(6) }

func readStoreList(path string) []map[string]any {
	data, err := os.ReadFile(path)
	if err != nil {
		return []map[string]any{}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return []map[string]any{}
	}
	arr, ok := v.([]any)
	if !ok {
		return []map[string]any{}
	}
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func readStoreListStrict(path string) ([]map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []map[string]any{}, nil
		}
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, &InputError{Message: "邮箱历史文件格式错误"}
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, &InputError{Message: "邮箱历史文件格式错误"}
	}
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, &InputError{Message: "邮箱历史文件格式错误"}
		}
		out = append(out, m)
	}
	return out, nil
}

func marshalIndented(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeStoreList(path string, items []map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if items == nil {
		items = []map[string]any{}
	}
	data, err := marshalIndented(items)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func normalizeStatus(value any, def string) string {
	status := strings.ToLower(textValue(value))
	if status == "" {
		return def
	}
	return status
}

func normalizeCapabilities(provider string, capabilities map[string]any) map[string]any {
	result := copyMap(capabilities)
	if provider == "local_ms_pool" {
		if _, ok := result["supports_alias"]; !ok {
			result["supports_alias"] = true
		}
		if _, ok := result["max_alias_count"]; !ok {
			result["max_alias_count"] = 6
		}
		if _, ok := result["supports_graph"]; !ok {
			result["supports_graph"] = true
		}
	}
	return result
}

func parentAddressOf(email string) string {
	text := strings.ToLower(textValue(email))
	idx := strings.LastIndex(text, "@")
	if idx < 0 {
		return text
	}
	local := text[:idx]
	domain := text[idx+1:]
	if plus := strings.Index(local, "+"); plus >= 0 {
		local = local[:plus]
	}
	return local + "@" + domain
}

// Store mirrors core.mailbox_store.MailboxStore.
type Store struct{}

// NewStore constructs a mailbox store.
func NewStore() *Store { return &Store{} }

func (s *Store) ListAccounts() []map[string]any {
	storeLock.RLock()
	defer storeLock.RUnlock()
	return readStoreList(accountsFilePath())
}

func (s *Store) ListAddresses() []map[string]any {
	storeLock.RLock()
	defer storeLock.RUnlock()
	return readStoreList(addressesFilePath())
}

func (s *Store) ListLinks() []map[string]any {
	storeLock.RLock()
	defer storeLock.RUnlock()
	return readStoreList(linksFilePath())
}

// ListResources mirrors MailboxStore.list_resources.
func (s *Store) ListResources() []map[string]any {
	canonical := ListResources()
	storeLock.RLock()
	accounts := readStoreList(accountsFilePath())
	addresses := readStoreList(addressesFilePath())
	links := readStoreList(linksFilePath())
	storeLock.RUnlock()
	legacy := legacyResources(accounts, addresses, links)
	canonicalAddresses := map[[2]string]bool{}
	for _, item := range canonical {
		canonicalAddresses[[2]string{
			strings.ToLower(textValue(item["provider"])),
			strings.ToLower(textValue(item["address"])),
		}] = true
	}
	out := make([]map[string]any, 0, len(canonical)+len(legacy))
	out = append(out, canonical...)
	for _, item := range legacy {
		key := [2]string{
			strings.ToLower(textValue(item["provider"])),
			strings.ToLower(textValue(item["address"])),
		}
		if !canonicalAddresses[key] {
			out = append(out, item)
		}
	}
	return out
}

// GetResourceDetails mirrors MailboxStore.get_resource_details.
func (s *Store) GetResourceDetails(addressID string) map[string]any {
	canonicalID := parsePublicResourceIDImpl(addressID)
	if canonicalID != 0 {
		resources := ListResourcesByID(canonicalID)
		if len(resources) == 0 {
			return nil
		}
		return map[string]any{"resource": resources[0], "account": nil, "address": nil, "link": nil}
	}
	address := s.GetAddress(addressID)
	if address == nil {
		return nil
	}
	account := s.GetAccount(core.Str(address["mailbox_account_id"]))
	var links []map[string]any
	for _, item := range s.ListLinks() {
		if core.Str(item["mailbox_address_id"]) == addressID {
			links = append(links, item)
		}
	}
	var accountList []map[string]any
	if account != nil {
		accountList = []map[string]any{account}
	}
	resource := legacyResources(accountList, []map[string]any{address}, links)[0]
	var link map[string]any
	for _, item := range links {
		if core.Str(item["id"]) == core.Str(resource["link_id"]) {
			link = item
			break
		}
	}
	return map[string]any{"resource": resource, "account": account, "address": address, "link": link}
}

func legacyResources(accounts, addresses, links []map[string]any) []map[string]any {
	accountByID := map[string]map[string]any{}
	for _, item := range accounts {
		accountByID[core.Str(item["id"])] = item
	}
	linksByAddress := map[string][]map[string]any{}
	for _, link := range links {
		key := core.Str(link["mailbox_address_id"])
		linksByAddress[key] = append(linksByAddress[key], link)
	}
	statusOf := func(account map[string]any, address map[string]any, link map[string]any) string {
		accountStatus := normalizeStatus(account["status"], "active")
		addressStatus := normalizeStatus(address["status"], "active")
		statuses := map[string]bool{accountStatus: true, addressStatus: true}
		if statuses["archived"] {
			return "archived"
		}
		if statuses["expired"] {
			return "expired"
		}
		if account == nil || statuses["disabled"] || statuses["inactive"] || statuses["error"] {
			return "disabled"
		}
		if link != nil {
			return "registered"
		}
		if core.Truthy(address["reserved"]) {
			return "allocated"
		}
		return "available"
	}
	resources := []map[string]any{}
	for _, address := range addresses {
		accountID := core.Str(address["mailbox_account_id"])
		account := accountByID[accountID]
		addressLinks := linksByAddress[core.Str(address["id"])]
		var link map[string]any
		for _, item := range addressLinks {
			status := core.Str(item["status"])
			if status == "" {
				status = "active"
			}
			if status == "active" {
				link = item
				break
			}
		}
		email := ""
		loginAccount := ""
		provider := ""
		accountStatus := "active"
		accountMeta := map[string]any{}
		accountUsage := map[string]any{}
		accountUpdated := ""
		accountCreated := ""
		if account != nil {
			email = core.Str(account["email"])
			loginAccount = core.Str(account["login_account"])
			if loginAccount == "" {
				loginAccount = email
			}
			provider = core.Str(account["provider"])
			if v := core.Str(account["status"]); v != "" {
				accountStatus = v
			}
			accountMeta = mapFrom(account["metadata"])
			accountUsage = mapFrom(account["usage"])
			accountUpdated = core.Str(account["updated_at"])
			accountCreated = core.Str(account["created_at"])
		}
		addr := core.Str(address["address"])
		if addr == "" {
			addr = email
		}
		addressType := core.Str(address["address_type"])
		if addressType == "" {
			addressType = "primary"
		}
		var chatgptAccountID any = nil
		chatgptAccountEmail := ""
		linkID := ""
		linkStatus := ""
		if link != nil {
			if v := core.ToInt(link["account_id"], 0); v != 0 {
				chatgptAccountID = v
			}
			chatgptAccountEmail = core.Str(link["account_email"])
			linkID = core.Str(link["id"])
			linkStatus = core.Str(link["status"])
		}
		updatedAt := core.Str(address["updated_at"])
		if updatedAt == "" {
			updatedAt = accountUpdated
		}
		createdAt := core.Str(address["created_at"])
		if createdAt == "" {
			createdAt = accountCreated
		}
		resources = append(resources, map[string]any{
			"id":                    core.Str(address["id"]),
			"resource_kind":         "address",
			"mailbox_account_id":    accountID,
			"mailbox_address_id":    core.Str(address["id"]),
			"address":               addr,
			"address_type":          addressType,
			"provider":              provider,
			"parent_email":          email,
			"login_account":         loginAccount,
			"status":                statusOf(account, address, link),
			"mailbox_status":        accountStatus,
			"reserved":              core.Truthy(address["reserved"]),
			"reserved_for":          copyMap(mapFrom(address["reserved_for"])),
			"usage":                 copyMap(accountUsage),
			"metadata":              map[string]any{"account": copyMap(accountMeta), "address": copyMap(mapFrom(address["metadata"]))},
			"chatgpt_account_id":    chatgptAccountID,
			"chatgpt_account_email": chatgptAccountEmail,
			"link_id":               linkID,
			"link_status":           linkStatus,
			"updated_at":            updatedAt,
			"created_at":            createdAt,
		})
	}
	order := map[string]int{"registered": 0, "allocated": 1, "available": 2, "disabled": 3}
	sort.SliceStable(resources, func(i, j int) bool {
		oi, okI := order[core.Str(resources[i]["status"])]
		if !okI {
			oi = 9
		}
		oj, okJ := order[core.Str(resources[j]["status"])]
		if !okJ {
			oj = 9
		}
		if oi != oj {
			return oi < oj
		}
		ui := core.Str(resources[i]["updated_at"])
		uj := core.Str(resources[j]["updated_at"])
		if ui != uj {
			return ui < uj
		}
		return core.Str(resources[i]["address"]) < core.Str(resources[j]["address"])
	})
	return resources
}

func (s *Store) GetAccount(accountID string) map[string]any {
	id := textValue(accountID)
	for _, item := range s.ListAccounts() {
		if core.Str(item["id"]) == id {
			return item
		}
	}
	return nil
}

func (s *Store) GetAddress(addressID string) map[string]any {
	id := textValue(addressID)
	for _, item := range s.ListAddresses() {
		if core.Str(item["id"]) == id {
			return item
		}
	}
	return nil
}

// CreateAccount mirrors MailboxStore.create_account.
func (s *Store) CreateAccount(data map[string]any) (map[string]any, error) {
	provider := textValue(data["provider"])
	if provider == "" {
		provider = "local_ms_pool"
	}
	email := textValue(data["email"])
	loginAccount := textValue(data["login_account"])
	if loginAccount == "" {
		loginAccount = email
	}
	if email == "" {
		return nil, &InputError{Message: "邮箱账号缺少 email"}
	}
	now := nowStoreISO()
	credentials := copyMap(mapFrom(data["credentials"]))
	capabilities := normalizeCapabilities(provider, mapFrom(data["capabilities"]))
	usage := copyMap(mapFrom(data["usage"]))
	metadata := copyMap(mapFrom(data["metadata"]))
	item := map[string]any{
		"id":            newStoreID("mbx"),
		"provider":      provider,
		"email":         email,
		"login_account": loginAccount,
		"status":        normalizeStatus(data["status"], "active"),
		"credentials":   credentials,
		"capabilities":  capabilities,
		"usage":         usage,
		"metadata":      metadata,
		"created_at":    now,
		"updated_at":    now,
	}
	if _, ok := credentials["email"]; !ok {
		credentials["email"] = email
	}
	if loginAccount != "" {
		if _, ok := credentials["login_account"]; !ok {
			credentials["login_account"] = loginAccount
		}
	}
	if provider == "local_ms_pool" {
		if _, ok := usage["capacity"]; !ok {
			cap := core.ToInt(capabilities["max_alias_count"], 6)
			if cap == 0 {
				cap = 6
			}
			usage["capacity"] = cap
		}
		if _, ok := usage["used_count"]; !ok {
			usage["used_count"] = 0
		}
	}
	storeLock.Lock()
	defer storeLock.Unlock()
	items := readStoreList(accountsFilePath())
	items = append(items, item)
	if err := writeStoreList(accountsFilePath(), items); err != nil {
		return nil, err
	}
	return item, nil
}

// UpdateAccount mirrors MailboxStore.update_account; data carries only present keys.
func (s *Store) UpdateAccount(accountID string, data map[string]any) (map[string]any, error) {
	id := textValue(accountID)
	storeLock.Lock()
	defer storeLock.Unlock()
	items := readStoreList(accountsFilePath())
	for index, item := range items {
		if core.Str(item["id"]) != id {
			continue
		}
		next := copyMap(item)
		for _, key := range []string{"provider", "email", "login_account", "status"} {
			if v, exists := data[key]; exists {
				if key == "status" {
					next[key] = normalizeStatus(v, "active")
				} else {
					next[key] = textValue(v)
				}
			}
		}
		for _, key := range []string{"credentials", "capabilities", "usage", "metadata"} {
			if v, exists := data[key]; exists {
				if m, ok := v.(map[string]any); ok {
					next[key] = copyMap(m)
				}
			}
		}
		next["updated_at"] = nowStoreISO()
		items[index] = next
		if err := writeStoreList(accountsFilePath(), items); err != nil {
			return nil, err
		}
		return next, nil
	}
	return nil, nil
}

// DeleteAccount mirrors MailboxStore.delete_account.
func (s *Store) DeleteAccount(accountID string) bool {
	canonicalID := parsePublicResourceIDImpl(accountID)
	if canonicalID != 0 {
		return ArchiveResource(canonicalID, "用户归档")
	}
	id := textValue(accountID)
	storeLock.Lock()
	defer storeLock.Unlock()
	accounts := readStoreList(accountsFilePath())
	addresses := readStoreList(addressesFilePath())
	links := readStoreList(linksFilePath())
	nextAccounts := make([]map[string]any, 0, len(accounts))
	found := false
	for _, item := range accounts {
		if core.Str(item["id"]) == id {
			found = true
			continue
		}
		nextAccounts = append(nextAccounts, item)
	}
	if !found {
		return false
	}
	addressIDs := map[string]bool{}
	nextAddresses := make([]map[string]any, 0, len(addresses))
	for _, item := range addresses {
		if core.Str(item["mailbox_account_id"]) == id {
			addressIDs[core.Str(item["id"])] = true
			continue
		}
		nextAddresses = append(nextAddresses, item)
	}
	_ = writeStoreList(accountsFilePath(), nextAccounts)
	_ = writeStoreList(addressesFilePath(), nextAddresses)
	nextLinks := make([]map[string]any, 0, len(links))
	for _, item := range links {
		if core.Str(item["mailbox_account_id"]) == id || addressIDs[core.Str(item["mailbox_address_id"])] {
			continue
		}
		nextLinks = append(nextLinks, item)
	}
	_ = writeStoreList(linksFilePath(), nextLinks)
	return true
}

// UpsertAddress mirrors MailboxStore.upsert_address.
func (s *Store) UpsertAddress(mailboxAccountID, address, addressType, status string, reserved bool, reservedFor, metadata map[string]any) (map[string]any, error) {
	mailboxAccountID = textValue(mailboxAccountID)
	address = textValue(address)
	if mailboxAccountID == "" || address == "" {
		return nil, &InputError{Message: "邮箱地址缺少 mailbox_account_id 或 address"}
	}
	now := nowStoreISO()
	storeLock.Lock()
	defer storeLock.Unlock()
	items := readStoreList(addressesFilePath())
	for index, item := range items {
		if core.Str(item["mailbox_account_id"]) == mailboxAccountID &&
			strings.EqualFold(textValue(item["address"]), address) {
			next := copyMap(item)
			newType := textValue(addressType)
			if newType == "" {
				newType = firstNonEmpty(item["address_type"], "primary")
			}
			next["address_type"] = newType
			defStatus := firstNonEmpty(item["status"], "active")
			next["status"] = normalizeStatus(status, defStatus)
			next["reserved"] = reserved
			next["reserved_for"] = copyMap(reservedFor)
			if len(metadata) > 0 {
				next["metadata"] = copyMap(metadata)
			} else if existingMeta, ok := next["metadata"].(map[string]any); ok && len(existingMeta) > 0 {
				// preserve existing metadata (mirrors dict(metadata or existing or {}))
			} else {
				next["metadata"] = map[string]any{}
			}
			next["updated_at"] = now
			items[index] = next
			if err := writeStoreList(addressesFilePath(), items); err != nil {
				return nil, err
			}
			return next, nil
		}
	}
	if addressType == "" {
		addressType = "primary"
	}
	item := map[string]any{
		"id":                 newStoreID("addr"),
		"mailbox_account_id": mailboxAccountID,
		"address":            address,
		"address_type":       textValue(addressType),
		"status":             normalizeStatus(status, "active"),
		"reserved":           reserved,
		"reserved_for":       copyMap(reservedFor),
		"last_otp_at":        nil,
		"metadata":           copyMap(metadata),
		"created_at":         now,
		"updated_at":         now,
	}
	items = append(items, item)
	if err := writeStoreList(addressesFilePath(), items); err != nil {
		return nil, err
	}
	return item, nil
}

// ReserveAddress mirrors MailboxStore.reserve_address.
func (s *Store) ReserveAddress(data map[string]any) (map[string]any, error) {
	mailboxAccountID := textValue(data["mailbox_account_id"])
	account := s.GetAccount(mailboxAccountID)
	if account == nil {
		return nil, &InputError{Message: "邮箱账号不存在"}
	}
	address := textValue(data["address"])
	addressType := textValue(data["address_type"])
	if addressType == "" {
		addressType = "primary"
	}
	metadata := copyMap(mapFrom(data["metadata"]))
	if address == "" {
		aliasIndex := core.ToInt(data["alias_index"], 0)
		if aliasIndex == 0 {
			aliasIndex = core.ToInt(metadata["alias_index"], 0)
		}
		if aliasIndex > 0 {
			email := textValue(account["email"])
			idx := strings.LastIndex(email, "@")
			if idx < 0 {
				return nil, &InputError{Message: "邮箱格式无效，无法生成别名"}
			}
			local, domain := email[:idx], email[idx+1:]
			if plus := strings.Index(local, "+"); plus >= 0 {
				local = local[:plus]
			}
			address = fmt.Sprintf("%s+reg%d@%s", local, aliasIndex, domain)
			addressType = "alias"
			metadata["alias_index"] = aliasIndex
		} else {
			address = textValue(account["email"])
		}
	}
	reservedFor := copyMap(mapFrom(data["reserved_for"]))
	reserved := true
	if v, exists := data["reserved"]; exists {
		reserved = core.Truthy(v)
	}
	item, err := s.UpsertAddress(mailboxAccountID, address, addressType, "active", reserved, reservedFor, metadata)
	if err != nil {
		return nil, err
	}
	s.refreshUsage(mailboxAccountID)
	return item, nil
}

// ReleaseAddress mirrors MailboxStore.release_address.
func (s *Store) ReleaseAddress(addressID string) (map[string]any, error) {
	addressID = textValue(addressID)
	canonicalID := parsePublicResourceIDImpl(addressID)
	if canonicalID != 0 {
		if err := ReleaseResource(canonicalID, "用户释放"); err != nil {
			return nil, err
		}
		resources := ListResourcesByID(canonicalID)
		if len(resources) == 0 {
			return nil, nil
		}
		return resources[0], nil
	}
	mailboxAccountID := ""
	var updated map[string]any
	storeLock.Lock()
	items := readStoreList(addressesFilePath())
	for index, item := range items {
		if core.Str(item["id"]) != addressID {
			continue
		}
		mailboxAccountID = textValue(item["mailbox_account_id"])
		next := copyMap(item)
		next["reserved"] = false
		next["reserved_for"] = map[string]any{}
		next["updated_at"] = nowStoreISO()
		items[index] = next
		_ = writeStoreList(addressesFilePath(), items)
		links := readStoreList(linksFilePath())
		kept := make([]map[string]any, 0, len(links))
		for _, link := range links {
			if core.Str(link["mailbox_address_id"]) != addressID {
				kept = append(kept, link)
			}
		}
		_ = writeStoreList(linksFilePath(), kept)
		updated = next
		break
	}
	storeLock.Unlock()
	if updated != nil && mailboxAccountID != "" {
		s.refreshUsage(mailboxAccountID)
	}
	return updated, nil
}

// LinkAccount mirrors MailboxStore.link_account.
func (s *Store) LinkAccount(platform string, accountID int, accountEmail, mailboxAddressID, purpose string) (map[string]any, error) {
	address := s.GetAddress(mailboxAddressID)
	if address == nil {
		return nil, &InputError{Message: "邮箱地址不存在"}
	}
	mailboxAccountID := textValue(address["mailbox_account_id"])
	now := nowStoreISO()
	platformText := textValue(platform)
	if platformText == "" {
		platformText = "chatgpt"
	}
	purposeText := textValue(purpose)
	if purposeText == "" {
		purposeText = "verification"
	}
	link := map[string]any{
		"id":                 newStoreID("link"),
		"platform":           platformText,
		"account_id":         accountID,
		"account_email":      textValue(accountEmail),
		"mailbox_address_id": textValue(mailboxAddressID),
		"mailbox_account_id": mailboxAccountID,
		"purpose":            purposeText,
		"status":             "active",
		"created_at":         now,
	}
	storeLock.Lock()
	links := readStoreList(linksFilePath())
	kept := make([]map[string]any, 0, len(links)+1)
	for _, item := range links {
		if core.Str(item["platform"]) == platformText &&
			core.ToInt(item["account_id"], 0) == accountID &&
			core.Str(item["purpose"]) == purposeText {
			continue
		}
		kept = append(kept, item)
	}
	kept = append(kept, link)
	_ = writeStoreList(linksFilePath(), kept)
	addresses := readStoreList(addressesFilePath())
	for index, item := range addresses {
		if core.Str(item["id"]) == textValue(mailboxAddressID) {
			next := copyMap(item)
			next["reserved"] = true
			next["reserved_for"] = map[string]any{
				"platform":   platformText,
				"account_id": accountID,
				"email":      textValue(accountEmail),
			}
			next["updated_at"] = now
			addresses[index] = next
			break
		}
	}
	_ = writeStoreList(addressesFilePath(), addresses)
	storeLock.Unlock()
	s.refreshUsage(mailboxAccountID)
	return link, nil
}

// UnlinkAccount mirrors MailboxStore.unlink_account.
func (s *Store) UnlinkAccount(platform string, accountID int, purpose string) bool {
	platformText := textValue(platform)
	if platformText == "" {
		platformText = "chatgpt"
	}
	purposeText := textValue(purpose)
	if purposeText == "" {
		purposeText = "verification"
	}
	storeLock.Lock()
	links := readStoreList(linksFilePath())
	removed := []map[string]any{}
	kept := []map[string]any{}
	for _, item := range links {
		if core.Str(item["platform"]) == platformText &&
			core.ToInt(item["account_id"], 0) == accountID &&
			core.Str(item["purpose"]) == purposeText {
			removed = append(removed, item)
		} else {
			kept = append(kept, item)
		}
	}
	if len(removed) == 0 {
		storeLock.Unlock()
		return false
	}
	removedIDs := map[string]bool{}
	for _, item := range removed {
		removedIDs[core.Str(item["mailbox_address_id"])] = true
	}
	_ = writeStoreList(linksFilePath(), kept)
	addresses := readStoreList(addressesFilePath())
	touchedAccounts := map[string]bool{}
	now := nowStoreISO()
	for index, item := range addresses {
		if removedIDs[core.Str(item["id"])] {
			next := copyMap(item)
			next["reserved"] = false
			next["reserved_for"] = map[string]any{}
			next["updated_at"] = now
			addresses[index] = next
			touchedAccounts[textValue(item["mailbox_account_id"])] = true
		}
	}
	_ = writeStoreList(addressesFilePath(), addresses)
	storeLock.Unlock()
	for accID := range touchedAccounts {
		s.refreshUsage(accID)
	}
	return true
}

// GetLinkForAccount mirrors MailboxStore.get_link_for_account.
func (s *Store) GetLinkForAccount(platform string, accountID int, purpose string) map[string]any {
	platformText := textValue(platform)
	if platformText == "" {
		platformText = "chatgpt"
	}
	purposeText := textValue(purpose)
	if purposeText == "" {
		purposeText = "verification"
	}
	for _, item := range s.ListLinks() {
		if core.Str(item["platform"]) == platformText &&
			core.ToInt(item["account_id"], 0) == accountID &&
			core.Str(item["purpose"]) == purposeText {
			return item
		}
	}
	return nil
}

func providerAccountMapFromRow(row map[string]any) map[string]any {
	return map[string]any{
		"provider_type":    "mailbox",
		"provider_name":    core.Str(row["provider_name"]),
		"login_identifier": core.Str(row["login_identifier"]),
		"display_name":     core.Str(row["display_name"]),
		"credentials":      core.ParseJSONObject(core.Str(row["credentials_json"])),
		"metadata":         core.ParseJSONObject(core.Str(row["metadata_json"])),
	}
}

func mergeExtraWithCredentials(extra, credentials map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range extra {
		out[k] = v
	}
	for k, v := range credentials {
		out[k] = v
	}
	return out
}

// ResolveMailboxForAccount mirrors MailboxStore.resolve_mailbox_for_account.
func (s *Store) ResolveMailboxForAccount(platform string, accountID int, purpose, proxy string, extra map[string]any) (providers.Mailbox, providers.MailboxAccount, map[string]any, error) {
	canonical := GetResourceForAccount(accountID)
	if canonical != nil {
		paRow := GetProviderAccountForResource(core.ToInt(canonical["id"], 0))
		if paRow == nil {
			return nil, providers.MailboxAccount{}, nil, errors.New("邮箱 provider 登录账号不存在")
		}
		providerAccount := providerAccountMapFromRow(paRow)
		credentials := mapFrom(providerAccount["credentials"])
		resourceID := core.ToInt(canonical["id"], 0)
		publicID := publicResourceIDImpl(resourceID)
		address := core.Str(canonical["address"])
		mailboxAccount := providers.MailboxAccount{
			Email:     address,
			AccountID: core.Str(canonical["resource_identifier"]),
			Extra: map[string]any{
				"provider_account":  providerAccount,
				"provider_resource": core.ParseJSONObject(core.Str(canonical["provider_resource_json"])),
			},
		}
		mailbox, err := providers.CreateMailbox(core.Str(canonical["provider_name"]), mergeExtraWithCredentials(extra, credentials), proxy)
		if err != nil {
			return nil, providers.MailboxAccount{}, nil, err
		}
		return mailbox, mailboxAccount, map[string]any{
			"link": map[string]any{
				"platform":           platform,
				"account_id":         accountID,
				"mailbox_address_id": publicID,
				"purpose":            purpose,
			},
			"address": map[string]any{"id": publicID, "address": address},
			"account": map[string]any{"id": publicID, "provider": core.Str(canonical["provider_name"])},
		}, nil
	}
	link := s.GetLinkForAccount(platform, accountID, purpose)
	if link == nil {
		return nil, providers.MailboxAccount{}, nil, errors.New("该账号未绑定验证邮箱")
	}
	address := s.GetAddress(core.Str(link["mailbox_address_id"]))
	if address == nil {
		return nil, providers.MailboxAccount{}, nil, errors.New("账号绑定的邮箱地址不存在")
	}
	account := s.GetAccount(core.Str(link["mailbox_account_id"]))
	if account == nil {
		return nil, providers.MailboxAccount{}, nil, errors.New("账号绑定的邮箱账号不存在")
	}
	provider := textValue(account["provider"])
	credentials := copyMap(mapFrom(account["credentials"]))
	if textValue(credentials["email"]) == "" {
		credentials["email"] = firstNonEmpty(account["email"], address["address"])
	}
	if textValue(credentials["login_account"]) == "" {
		credentials["login_account"] = firstNonEmpty(account["login_account"], account["email"])
	}
	accMeta := mapFrom(account["metadata"])
	addrMeta := mapFrom(address["metadata"])
	combinedMeta := map[string]any{}
	for k, v := range accMeta {
		combinedMeta[k] = v
	}
	for k, v := range addrMeta {
		combinedMeta[k] = v
	}
	combinedMeta["parent_email"] = core.Str(account["email"])
	mailboxAccount := providers.MailboxAccount{
		Email:     textValue(address["address"]),
		AccountID: textValue(address["id"]),
		Extra: map[string]any{
			"provider_account": map[string]any{
				"provider_type":    "mailbox",
				"provider_name":    provider,
				"login_identifier": firstNonEmpty(account["login_account"], account["email"]),
				"display_name":     firstNonEmpty(address["address"], account["email"]),
				"credentials":      credentials,
				"metadata":         combinedMeta,
			},
		},
	}
	mailbox, err := providers.CreateMailbox(provider, mergeExtraWithCredentials(extra, credentials), proxy)
	if err != nil {
		return nil, providers.MailboxAccount{}, nil, err
	}
	return mailbox, mailboxAccount, map[string]any{"link": link, "address": address, "account": account}, nil
}

// ResolveMailboxForAddress mirrors MailboxStore.resolve_mailbox_for_address.
func (s *Store) ResolveMailboxForAddress(mailboxAddressID, proxy string, extra map[string]any) (providers.Mailbox, providers.MailboxAccount, map[string]any, error) {
	canonicalID := parsePublicResourceIDImpl(textValue(mailboxAddressID))
	if canonicalID != 0 {
		resource := GetResource(canonicalID)
		if resource == nil {
			return nil, providers.MailboxAccount{}, nil, errors.New("邮箱资源不存在")
		}
		paRow := GetProviderAccountForResource(canonicalID)
		if paRow == nil {
			return nil, providers.MailboxAccount{}, nil, errors.New("邮箱 provider 登录账号不存在")
		}
		providerAccount := providerAccountMapFromRow(paRow)
		credentials := mapFrom(providerAccount["credentials"])
		resourceID := core.ToInt(resource["id"], 0)
		publicID := publicResourceIDImpl(resourceID)
		address := core.Str(resource["address"])
		mailboxAccount := providers.MailboxAccount{
			Email:     address,
			AccountID: core.Str(resource["resource_identifier"]),
			Extra: map[string]any{
				"provider_account":  providerAccount,
				"provider_resource": core.ParseJSONObject(core.Str(resource["provider_resource_json"])),
			},
		}
		mailbox, err := providers.CreateMailbox(core.Str(resource["provider_name"]), mergeExtraWithCredentials(extra, credentials), proxy)
		if err != nil {
			return nil, providers.MailboxAccount{}, nil, err
		}
		return mailbox, mailboxAccount, map[string]any{
			"address": map[string]any{"id": publicID, "address": address},
			"account": map[string]any{"id": publicID, "provider": core.Str(resource["provider_name"])},
		}, nil
	}
	address := s.GetAddress(textValue(mailboxAddressID))
	if address == nil {
		return nil, providers.MailboxAccount{}, nil, errors.New("邮箱地址不存在")
	}
	account := s.GetAccount(core.Str(address["mailbox_account_id"]))
	if account == nil {
		return nil, providers.MailboxAccount{}, nil, errors.New("邮箱地址所属账号不存在")
	}
	provider := textValue(account["provider"])
	credentials := copyMap(mapFrom(account["credentials"]))
	if textValue(credentials["email"]) == "" {
		credentials["email"] = firstNonEmpty(account["email"], address["address"])
	}
	if textValue(credentials["login_account"]) == "" {
		credentials["login_account"] = firstNonEmpty(account["login_account"], account["email"])
	}
	accMeta := mapFrom(account["metadata"])
	addrMeta := mapFrom(address["metadata"])
	combinedMeta := map[string]any{}
	for k, v := range accMeta {
		combinedMeta[k] = v
	}
	for k, v := range addrMeta {
		combinedMeta[k] = v
	}
	combinedMeta["parent_email"] = core.Str(account["email"])
	mailboxAccount := providers.MailboxAccount{
		Email:     textValue(address["address"]),
		AccountID: textValue(address["id"]),
		Extra: map[string]any{
			"provider_account": map[string]any{
				"provider_type":    "mailbox",
				"provider_name":    provider,
				"login_identifier": firstNonEmpty(account["login_account"], account["email"]),
				"display_name":     firstNonEmpty(address["address"], account["email"]),
				"credentials":      credentials,
				"metadata":         combinedMeta,
			},
		},
	}
	mailbox, err := providers.CreateMailbox(provider, mergeExtraWithCredentials(extra, credentials), proxy)
	if err != nil {
		return nil, providers.MailboxAccount{}, nil, err
	}
	return mailbox, mailboxAccount, map[string]any{"address": address, "account": account}, nil
}

// ListMessagesForAddress mirrors MailboxStore.list_messages_for_address.
func (s *Store) ListMessagesForAddress(mailboxAddressID string, limit int, proxy string, extra map[string]any) ([]map[string]any, error) {
	mailbox, mailboxAccount, _, err := s.ResolveMailboxForAddress(mailboxAddressID, proxy, extra)
	if err != nil {
		return nil, err
	}
	messages, err := mailbox.ListMessages(mailboxAccount, limit)
	if err != nil {
		return nil, err
	}
	if messages == nil {
		messages = []map[string]any{}
	}
	return messages, nil
}

func extractMailboxMaterial(extra map[string]any, fallbackEmail, fallbackProvider string) map[string]any {
	extra = copyMap(extra)
	identity := mapFrom(extra["identity"])
	mailboxSnapshot := mapFrom(identity["mailbox"])
	if len(mailboxSnapshot) == 0 {
		mailboxSnapshot = mapFrom(extra["verification_mailbox"])
	}
	providerAccount := mapFrom(identity["provider_account"])
	if len(providerAccount) == 0 {
		providerAccount = mapFrom(extra["provider_account"])
	}
	providerResource := mapFrom(identity["provider_resource"])
	if len(providerResource) == 0 {
		providerResource = mapFrom(extra["provider_resource"])
	}
	if len(providerAccount) == 0 {
		for _, item := range core.AsAnyList(extra["provider_accounts"]) {
			if m, ok := item.(map[string]any); ok && core.Str(m["provider_type"]) == "mailbox" {
				providerAccount = copyMap(m)
				break
			}
		}
	}
	if len(providerResource) == 0 {
		for _, item := range core.AsAnyList(extra["provider_resources"]) {
			if m, ok := item.(map[string]any); ok && core.Str(m["resource_type"]) == "mailbox" {
				providerResource = copyMap(m)
				break
			}
		}
	}
	provider := firstNonEmpty(providerAccount["provider_name"], providerResource["provider_name"], mailboxSnapshot["provider"], fallbackProvider)
	address := firstNonEmpty(mailboxSnapshot["email"], providerResource["handle"], fallbackEmail)
	credentials := copyMap(mapFrom(providerAccount["credentials"]))
	parentEmail := firstNonEmpty(credentials["email"], mapFrom(providerAccount["metadata"])["parent_email"], mapFrom(providerResource["metadata"])["parent_email"], address)
	return map[string]any{
		"provider":          provider,
		"address":           address,
		"credentials":       credentials,
		"parent_email":      parentEmail,
		"provider_account":  providerAccount,
		"provider_resource": providerResource,
	}
}

func (s *Store) upsertMailboxResource(provider, address string, credentials map[string]any, parentEmail string, providerAccount, providerResource, reservedFor map[string]any) map[string]any {
	provider = textValue(provider)
	address = textValue(address)
	if provider == "" || address == "" {
		return nil
	}
	credentials = copyMap(credentials)
	parentEmail = textValue(parentEmail)
	if parentEmail == "" {
		parentEmail = firstNonEmpty(credentials["email"], address)
	}
	providerAccount = copyMap(providerAccount)
	providerResource = copyMap(providerResource)
	var mailboxAccount map[string]any
	storeLock.Lock()
	accounts := readStoreList(accountsFilePath())
	for _, item := range accounts {
		if core.Str(item["provider"]) == provider &&
			parentAddressOf(core.Str(item["email"])) == parentAddressOf(parentEmail) {
			mailboxAccount = item
			break
		}
	}
	if mailboxAccount == nil {
		storeLock.Unlock()
		created, err := s.CreateAccount(map[string]any{
			"provider":      provider,
			"email":         parentEmail,
			"login_account": firstNonEmpty(credentials["login_account"], parentEmail),
			"credentials":   credentials,
			"metadata":      copyMap(mapFrom(providerAccount["metadata"])),
		})
		if err != nil {
			return nil
		}
		mailboxAccount = created
	} else {
		merged := copyMap(mapFrom(mailboxAccount["credentials"]))
		for k, v := range credentials {
			if v != nil && core.Str(v) != "" {
				merged[k] = v
			}
		}
		_ = writeStoreList(accountsFilePath(), func() []map[string]any {
			out := []map[string]any{}
			for _, item := range readStoreList(accountsFilePath()) {
				if core.Str(item["id"]) == core.Str(mailboxAccount["id"]) {
					next := copyMap(item)
					next["credentials"] = merged
					next["updated_at"] = nowStoreISO()
					out = append(out, next)
					continue
				}
				out = append(out, item)
			}
			return out
		}())
		storeLock.Unlock()
		mailboxAccount = s.GetAccount(core.Str(mailboxAccount["id"]))
		if mailboxAccount == nil {
			mailboxAccount = map[string]any{"id": ""}
		}
	}
	addressType := "primary"
	if parentAddressOf(address) == parentAddressOf(parentEmail) && strings.ToLower(address) != strings.ToLower(parentEmail) {
		addressType = "alias"
	}
	addressItem, err := s.UpsertAddress(core.Str(mailboxAccount["id"]), address, addressType, "active", true,
		reservedFor, copyMap(mapFrom(providerResource["metadata"])))
	if err != nil {
		return nil
	}
	s.refreshUsage(core.Str(mailboxAccount["id"]))
	return map[string]any{"account": mailboxAccount, "address": addressItem}
}

// RecordAllocatedMailbox mirrors MailboxStore.record_allocated_mailbox.
func (s *Store) RecordAllocatedMailbox(platform string, mailboxAccount providers.MailboxAccount, provider string, reservedFor map[string]any) map[string]any {
	mailboxExtra := copyMap(mailboxAccount.Extra)
	material := extractMailboxMaterial(map[string]any{
		"provider_account":  mailboxExtra["provider_account"],
		"provider_resource": mailboxExtra["provider_resource"],
		"identity": map[string]any{
			"mailbox": map[string]any{
				"provider":   provider,
				"email":      mailboxAccount.Email,
				"account_id": mailboxAccount.AccountID,
			},
			"provider_account":  mailboxExtra["provider_account"],
			"provider_resource": mailboxExtra["provider_resource"],
		},
	}, mailboxAccount.Email, provider)
	allocationReservedFor := map[string]any{"platform": textValue(platform), "status": "allocated"}
	if textValue(platform) == "" {
		allocationReservedFor["platform"] = "chatgpt"
	}
	for k, v := range reservedFor {
		allocationReservedFor[k] = v
	}
	return s.upsertMailboxResource(
		textValue(material["provider"]), textValue(material["address"]), mapFrom(material["credentials"]),
		textValue(material["parent_email"]), mapFrom(material["provider_account"]),
		mapFrom(material["provider_resource"]), allocationReservedFor,
	)
}

// RecordRegistrationLink mirrors MailboxStore.record_registration_link.
// platformAccount carries keys platform/email/extra (see accounts.PlatformAccount).
func (s *Store) RecordRegistrationLink(accountID int, platformAccount map[string]any) map[string]any {
	extra := mapFrom(platformAccount["extra"])
	platform := firstNonEmpty(platformAccount["platform"], "chatgpt")
	email := core.Str(platformAccount["email"])
	material := extractMailboxMaterial(extra, email, "")
	resource := s.upsertMailboxResource(
		textValue(material["provider"]), textValue(material["address"]), mapFrom(material["credentials"]),
		textValue(material["parent_email"]), mapFrom(material["provider_account"]),
		mapFrom(material["provider_resource"]), map[string]any{
			"platform":   platform,
			"account_id": accountID,
			"email":      firstNonEmpty(email, material["address"]),
		},
	)
	if resource == nil {
		return nil
	}
	addressItem := mapFrom(resource["address"])
	link, err := s.LinkAccount(platform, accountID, firstNonEmpty(email, material["address"]), core.Str(addressItem["id"]), "verification")
	if err != nil {
		return nil
	}
	return link
}

// RecordRegistrationLinkForAccount is a convenience wrapper around RecordRegistrationLink.
func (s *Store) RecordRegistrationLinkForAccount(accountID int, platform, email string, extra map[string]any) map[string]any {
	return s.RecordRegistrationLink(accountID, map[string]any{
		"platform": platform,
		"email":    email,
		"extra":    extra,
	})
}

func (s *Store) refreshUsage(mailboxAccountID string) {
	mailboxAccountID = textValue(mailboxAccountID)
	if mailboxAccountID == "" {
		return
	}
	storeLock.Lock()
	defer storeLock.Unlock()
	accounts := readStoreList(accountsFilePath())
	addresses := readStoreList(addressesFilePath())
	used := 0
	for _, item := range addresses {
		if core.Str(item["mailbox_account_id"]) == mailboxAccountID && core.Truthy(item["reserved"]) {
			used++
		}
	}
	for index, item := range accounts {
		if core.Str(item["id"]) != mailboxAccountID {
			continue
		}
		next := copyMap(item)
		usage := copyMap(mapFrom(next["usage"]))
		usage["used_count"] = used
		if _, ok := usage["capacity"]; !ok {
			cap := core.ToInt(mapFrom(next["capabilities"])["max_alias_count"], 0)
			if cap == 0 {
				if used > 1 {
					cap = used
				} else {
					cap = 1
				}
			}
			usage["capacity"] = cap
		}
		next["usage"] = usage
		next["updated_at"] = nowStoreISO()
		accounts[index] = next
		_ = writeStoreList(accountsFilePath(), accounts)
		return
	}
}

func poolConfigPath(q queryable) string {
	var raw sql.NullString
	if err := q.QueryRow(`SELECT config_json FROM provider_settings WHERE provider_type='mailbox' AND provider_key='api_mailbox' LIMIT 1`).Scan(&raw); err != nil {
		return ""
	}
	cfg := core.ParseJSONObject(raw.String)
	return textValue(cfg["api_mailbox_pool_file"])
}

func resolvePoolPath(filename string) string {
	path := filename
	if strings.HasPrefix(path, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), string(os.PathSeparator)))
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(core.ProjectRoot(), path)
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

func writePoolFileAtomic(path string, expected, replacement []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".email-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(replacement); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, expected) {
		return errors.New("邮箱池文件已变更")
	}
	return os.Rename(tmpName, path)
}

func removePoolFileEmails(q queryable, emails map[string]bool, rollback *[]func() error) error {
	if len(emails) == 0 {
		return nil
	}
	filename := poolConfigPath(q)
	if filename == "" {
		return nil
	}
	path := resolvePoolPath(filename)
	info, err := os.Stat(path)
	if err != nil {
		return &InputError{Message: "邮箱池配置文件无效"}
	}
	if strings.ToLower(filepath.Ext(path)) != ".json" || info.Size() > providers.MaxPoolFileSize {
		return &InputError{Message: "邮箱池配置文件无效"}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	after, err := providers.WithoutPoolEmails(before, emails)
	if err != nil {
		return &InputError{Message: "邮箱池配置文件无效"}
	}
	if bytes.Equal(after, before) {
		return nil
	}
	if err := writePoolFileAtomic(path, before, after); err != nil {
		return err
	}
	*rollback = append(*rollback, func() error {
		return writePoolFileAtomic(path, after, before)
	})
	return nil
}

type connQueryable struct {
	ctx  context.Context
	conn *sql.Conn
}

func (c connQueryable) QueryRow(query string, args ...any) *sql.Row {
	return c.conn.QueryRowContext(c.ctx, query, args...)
}

func (c connQueryable) Query(query string, args ...any) (*sql.Rows, error) {
	return c.conn.QueryContext(c.ctx, query, args...)
}

func (c connQueryable) Exec(query string, args ...any) (sql.Result, error) {
	return c.conn.ExecContext(c.ctx, query, args...)
}

type legacyPurgeData struct {
	accounts     []map[string]any
	addresses    []map[string]any
	links        []map[string]any
	rawAccounts  []byte
	rawAddresses []byte
	rawLinks     []byte
	hasAccounts  bool
	hasAddresses bool
	hasLinks     bool
}

func (s *Store) purgeLegacy(requested map[string]bool, versions map[string]string, addresses map[[2]string]bool, removed, protected map[string]bool, rollback *[]func() error) error {
	data := legacyPurgeData{}
	var err error
	accPath, addrPath, linkPath := accountsFilePath(), addressesFilePath(), linksFilePath()
	readStrictWithRaw := func(path string) ([]map[string]any, []byte, bool, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return []map[string]any{}, nil, false, nil
			}
			return nil, nil, false, err
		}
		rows, err := readStoreListStrict(path)
		if err != nil {
			return nil, nil, true, err
		}
		return rows, raw, true, nil
	}
	if data.accounts, data.rawAccounts, data.hasAccounts, err = readStrictWithRaw(accPath); err != nil {
		return err
	}
	if _, statErr := os.Stat(addrPath); statErr == nil {
		if data.addresses, data.rawAddresses, data.hasAddresses, err = readStrictWithRaw(addrPath); err != nil {
			return err
		}
	} else {
		data.addresses = []map[string]any{}
	}
	if data.links, data.rawLinks, data.hasLinks, err = readStrictWithRaw(linkPath); err != nil {
		return err
	}
	discarded := map[string]bool{}
	parents := map[string]bool{}
	legacyEmails := map[[2]string]bool{}
	for _, item := range legacyResources(data.accounts, data.addresses, data.links) {
		key := core.Str(item["id"])
		providerKey := strings.ToLower(textValue(item["provider"]))
		addressKey := strings.ToLower(textValue(item["address"]))
		duplicate := addresses[[2]string{providerKey, addressKey}]
		if requested[key] {
			changedVersion := false
			if v, ok := versions[key]; ok && v != core.Str(item["updated_at"]) {
				changedVersion = true
			}
			if !duplicate && (core.Str(item["status"]) == "allocated" || changedVersion) {
				protected[key] = true
				continue
			}
			removed[key] = true
		} else if !duplicate {
			continue
		}
		discarded[key] = true
		parents[core.Str(item["mailbox_account_id"])] = true
		if providerKey == "api_mailbox" {
			legacyEmails[[2]string{"api_mailbox", addressKey}] = true
		}
	}
	for k := range legacyEmails {
		addresses[k] = true
	}
	if len(discarded) == 0 {
		return nil
	}
	keptAddresses := []map[string]any{}
	remainingParents := map[string]bool{}
	for _, row := range data.addresses {
		if discarded[core.Str(row["id"])] {
			continue
		}
		keptAddresses = append(keptAddresses, row)
		remainingParents[core.Str(row["mailbox_account_id"])] = true
	}
	orphaned := map[string]bool{}
	for parent := range parents {
		if !remainingParents[parent] {
			orphaned[parent] = true
		}
	}
	keptLinks := []map[string]any{}
	for _, row := range data.links {
		if !discarded[core.Str(row["mailbox_address_id"])] {
			keptLinks = append(keptLinks, row)
		}
	}
	keptAccounts := []map[string]any{}
	for _, row := range data.accounts {
		if !orphaned[core.Str(row["id"])] {
			keptAccounts = append(keptAccounts, row)
		}
	}
	writeWithRollback := func(path string, rows []map[string]any, before []byte, existed bool, changed bool) error {
		if !changed {
			return nil
		}
		newBytes, err := marshalIndented(rows)
		if err != nil {
			return err
		}
		if existed && bytes.Equal(newBytes, before) {
			return nil
		}
		if err := writeStoreList(path, rows); err != nil {
			return err
		}
		if existed {
			*rollback = append(*rollback, func() error {
				return os.WriteFile(path, before, 0o644)
			})
		} else {
			*rollback = append(*rollback, func() error {
				return os.Remove(path)
			})
		}
		return nil
	}
	if data.hasLinks && len(keptLinks) != len(data.links) {
		if err := writeWithRollback(linkPath, keptLinks, data.rawLinks, data.hasLinks, true); err != nil {
			return err
		}
	}
	if data.hasAddresses && len(keptAddresses) != len(data.addresses) {
		if err := writeWithRollback(addrPath, keptAddresses, data.rawAddresses, data.hasAddresses, true); err != nil {
			return err
		}
	}
	if len(keptAccounts) != len(data.accounts) {
		if err := writeWithRollback(accPath, keptAccounts, data.rawAccounts, data.hasAccounts, true); err != nil {
			return err
		}
	}
	return nil
}

// PurgeResources mirrors MailboxStore.purge_resources.
func (s *Store) PurgeResources(ids []string, versions map[string]string) (map[string]any, error) {
	requested := map[string]bool{}
	for _, id := range ids {
		requested[id] = true
	}
	canonical := []int{}
	for key := range requested {
		if strings.HasPrefix(key, "mbr_") {
			number := parsePublicResourceIDImpl(key)
			if number <= 0 || key != publicResourceIDImpl(number) {
				return nil, &InputError{Message: "邮箱资源 ID 无效"}
			}
			canonical = append(canonical, number)
		}
	}
	ctx := context.Background()
	conn, err := core.DB().Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return nil, err
	}
	committed := false
	var rollback []func() error
	runRollback := func() {
		for i := len(rollback) - 1; i >= 0; i-- {
			_ = rollback[i]()
		}
	}
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
			runRollback()
		}
	}()
	q := connQueryable{ctx: ctx, conn: conn}
	res, err := PurgeResourcesDB(q, canonical, versions)
	if err != nil {
		return nil, err
	}
	storeLock.Lock()
	if _, statErr := os.Stat(addressesFilePath()); statErr == nil {
		err = s.purgeLegacy(requested, versions, res.Addresses, res.Removed, res.Protected, &rollback)
	}
	storeLock.Unlock()
	if err != nil {
		return nil, err
	}
	emails := map[string]bool{}
	for pair := range res.Addresses {
		if pair[0] == "api_mailbox" && pair[1] != "" {
			emails[pair[1]] = true
		}
	}
	if err := removePoolFileEmails(q, emails, &rollback); err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return nil, err
	}
	committed = true
	protectedIDs := make([]string, 0, len(res.Protected))
	for key := range res.Protected {
		protectedIDs = append(protectedIDs, key)
	}
	sort.Strings(protectedIDs)
	missing := 0
	for key := range requested {
		if !res.Removed[key] && !res.Protected[key] {
			missing++
		}
	}
	return map[string]any{
		"deleted":       len(res.Removed),
		"protected_ids": protectedIDs,
		"missing":       missing,
	}, nil
}
