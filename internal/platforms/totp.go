package platforms

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const totpAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"

func generateTOTPSecret(length int) string {
	if length <= 0 {
		length = 32
	}
	if length < 16 {
		length = 16
	}
	return randomCharset(length, totpAlphabet)
}

func normalizeTOTPSecret(secret any) string {
	text := strings.ToUpper(strings.TrimSpace(strVal(secret)))
	text = strings.ReplaceAll(text, " ", "")
	text = strings.ReplaceAll(text, "-", "")
	var sb strings.Builder
	for _, ch := range text {
		if strings.ContainsRune(totpAlphabet, ch) {
			sb.WriteRune(ch)
		}
	}
	return sb.String()
}

func decodeTOTPSecret(secret any) ([]byte, error) {
	normalized := normalizeTOTPSecret(secret)
	if normalized == "" {
		return nil, fmt.Errorf("TOTP 密钥为空或格式无效")
	}
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(normalized)
	if err != nil {
		padding := strings.Repeat("=", (8-len(normalized)%8)%8)
		raw, err = base32.StdEncoding.DecodeString(normalized + padding)
	}
	if err != nil {
		return nil, fmt.Errorf("TOTP 密钥不是有效的 Base32")
	}
	return raw, nil
}

// totpCode mirrors core.totp.totp_code.
func totpCode(secret any, at float64, digits, period int) (string, error) {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	if period <= 0 {
		period = 30
	}
	if digits < 6 {
		digits = 6
	}
	if at <= 0 {
		at = float64(time.Now().Unix())
	}
	counter := uint64(int64(at) / int64(period))
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	digest := mac.Sum(nil)
	offset := digest[len(digest)-1] & 0x0f
	code := (uint32(digest[offset])&0x7f)<<24 |
		uint32(digest[offset+1])<<16 |
		uint32(digest[offset+2])<<8 |
		uint32(digest[offset+3])
	mod := uint32(1)
	for i := 0; i < digits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, code%mod), nil
}

func totpProvisioningURI(secret any, email, issuer string) string {
	if issuer == "" {
		issuer = "OpenAI"
	}
	normalized := normalizeTOTPSecret(secret)
	label := url.QueryEscape(issuer + ":" + strings.TrimSpace(email))
	return fmt.Sprintf(
		"otpauth://totp/%s?secret=%s&issuer=%s&algorithm=SHA1&digits=6&period=30",
		label, normalized, url.QueryEscape(issuer),
	)
}
