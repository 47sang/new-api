package mcpagent

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

var (
	authorizationPattern   = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*)(?:bearer\s+)?[^\s,;]+`)
	xAPIKeyPattern         = regexp.MustCompile(`(?i)(x-api-key\s*[:=]\s*)[^\r\n]+`)
	cookiePattern          = regexp.MustCompile(`(?i)((?:set-)?cookie\s*[:=]\s*)[^\r\n]+`)
	apiKeyPattern          = regexp.MustCompile(`\b(?:sk|ark)-[A-Za-z0-9_-]{8,}\b`)
	urlSecretPattern       = regexp.MustCompile(`(?i)([?&](?:access_token|token|api_?key|key|password|passwd|secret|signature|sig)=)[^&\s]+`)
	dsnPasswordPattern     = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^:/\s]+:)[^@\s]+(@)`)
	phonePattern           = regexp.MustCompile(`\b1[3-9][0-9]{9}\b`)
	jwtPattern             = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b`)
	dataImagePattern       = regexp.MustCompile(`(?i)data:image/[^;\s]+;base64,[A-Za-z0-9+/=]+`)
	base64Pattern          = regexp.MustCompile(`\b[A-Za-z0-9+/]{128,}={0,2}\b`)
	blobPlaceholderPattern = regexp.MustCompile(`\[\[blob:[0-9a-fA-F]{64}\]\]`)
	privateKeyPattern      = regexp.MustCompile(`(?s)-----BEGIN [^-]+-----.*?-----END [^-]+-----`)
	jsonSecretPattern      = regexp.MustCompile(`(?i)("(?:password|passwd|token|api_?key|x-api_?key|secret|authorization|cookie|set-cookie|credential|private_?key|access_?key|verification_?code|verify_?code|captcha|otp|sms_?code)"\s*:\s*)(?:"(?:\\.|[^"\\])*(?:"|$)|[^,}\r\n]*)`)
	verificationPattern    = regexp.MustCompile(`(?i)((?:verification_?code|verify_?code|captcha|sms_?code|otp)\s*[:=]\s*)[^\s,;，；]+`)
	verificationCNPattern  = regexp.MustCompile(`((?:验证码|校验码)\s*[:：=]\s*)[^\s,;，；]+`)
)

const (
	maxTextBytes    = 4096
	maxRawBodyBytes = 1 << 20
)

// RedactText 对日志、错误摘要和自由文本做统一脱敏，并按字节安全限制长度。
func RedactText(value string) string {
	redacted, _ := redactTextWithStatus(value)
	return redacted
}

func redactTextWithStatus(value string) (string, bool) {
	return redactTextWithLimit(value, maxTextBytes)
}

func redactBodyTextWithStatus(value string) (string, bool) {
	return redactTextWithLimit(value, maxRawBodyBytes)
}

func redactTextWithLimit(value string, limit int) (string, bool) {
	if value == "" {
		return "", false
	}
	truncated := len(value) > limit
	value = privateKeyPattern.ReplaceAllString(value, "已遮住")
	value = dataImagePattern.ReplaceAllString(value, "[已折叠：内联图片]")
	value = blobPlaceholderPattern.ReplaceAllString(value, "[已折叠：Base64载荷]")
	value = authorizationPattern.ReplaceAllString(value, "${1}已遮住")
	value = xAPIKeyPattern.ReplaceAllString(value, "${1}已遮住")
	value = cookiePattern.ReplaceAllString(value, "${1}已遮住")
	value = dsnPasswordPattern.ReplaceAllString(value, "${1}已遮住${2}")
	value = urlSecretPattern.ReplaceAllString(value, "${1}已遮住")
	value = apiKeyPattern.ReplaceAllString(value, "已遮住")
	value = jwtPattern.ReplaceAllString(value, "已遮住")
	value = phonePattern.ReplaceAllString(value, "已遮住")
	value = base64Pattern.ReplaceAllString(value, "[已折叠：Base64]")
	value = verificationPattern.ReplaceAllString(value, "${1}已遮住")
	value = verificationCNPattern.ReplaceAllString(value, "${1}已遮住")
	value = jsonSecretPattern.ReplaceAllString(value, `${1}"已遮住"`)
	return truncateUTF8Bytes(value, limit), truncated
}

// RedactBody 优先按 JSON 原始结构脱敏，保留 json.Number/RawMessage 的数字文本；
// 非法或未闭合 JSON 退回文本脱敏，最后才按字节安全截断。
func RedactBody(value string) string {
	redacted, _ := RedactBodyWithStatus(value)
	return redacted
}

func RedactBodyWithStatus(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	if redacted, nestedTruncated, err := redactJSONRawWithLimit([]byte(value), maxRawBodyBytes); err == nil {
		truncated := nestedTruncated || len(redacted) > maxRawBodyBytes
		return truncateUTF8Bytes(string(redacted), maxRawBodyBytes), truncated
	}
	return redactBodyTextWithStatus(value)
}

func redactJSONRaw(data []byte) ([]byte, bool, error) {
	return redactJSONRawWithLimit(data, maxTextBytes)
}

func redactJSONRawWithLimit(data []byte, textLimit int) ([]byte, bool, error) {
	var raw json.RawMessage
	if err := common.Unmarshal(data, &raw); err != nil {
		return nil, false, err
	}
	return redactRawValue(raw, 0, textLimit)
}

func redactRawValue(raw json.RawMessage, depth int, textLimit int) (json.RawMessage, bool, error) {
	if depth > 64 {
		return nil, false, &json.UnsupportedValueError{Str: "JSON nesting is too deep"}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false, &json.UnsupportedValueError{Str: "empty JSON value"}
	}
	switch trimmed[0] {
	case '{':
		var object map[string]json.RawMessage
		if err := common.Unmarshal(trimmed, &object); err != nil {
			return nil, false, err
		}
		keys := make([]string, 0, len(object))
		for key := range object {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		var buffer bytes.Buffer
		buffer.WriteByte('{')
		truncated := false
		for i, key := range keys {
			if i > 0 {
				buffer.WriteByte(',')
			}
			encodedKey, err := common.Marshal(key)
			if err != nil {
				return nil, false, err
			}
			buffer.Write(encodedKey)
			buffer.WriteByte(':')
			if sensitiveKey(key) {
				buffer.WriteString(`"已遮住"`)
				continue
			}
			value, valueTruncated, err := redactRawValue(object[key], depth+1, textLimit)
			if err != nil {
				return nil, false, err
			}
			truncated = truncated || valueTruncated
			buffer.Write(value)
		}
		buffer.WriteByte('}')
		return json.RawMessage(buffer.Bytes()), truncated, nil
	case '[':
		var array []json.RawMessage
		if err := common.Unmarshal(trimmed, &array); err != nil {
			return nil, false, err
		}
		var buffer bytes.Buffer
		buffer.WriteByte('[')
		truncated := false
		for i := range array {
			if i > 0 {
				buffer.WriteByte(',')
			}
			value, valueTruncated, err := redactRawValue(array[i], depth+1, textLimit)
			if err != nil {
				return nil, false, err
			}
			truncated = truncated || valueTruncated
			buffer.Write(value)
		}
		buffer.WriteByte(']')
		return json.RawMessage(buffer.Bytes()), truncated, nil
	case '"':
		var value string
		if err := common.Unmarshal(trimmed, &value); err != nil {
			return nil, false, err
		}
		redacted, truncated := redactTextWithLimit(value, textLimit)
		encoded, err := common.Marshal(redacted)
		return json.RawMessage(encoded), truncated, err
	default:
		return trimmed, false, nil
	}
}

func sensitiveKey(key string) bool {
	normalized := strings.ToLower(strings.TrimSpace(key))
	normalized = strings.NewReplacer("_", "", "-", "", ".", "").Replace(normalized)
	switch normalized {
	case "password", "passwd", "token", "accesstoken", "refreshtoken", "apikey", "xapikey", "secret", "clientsecret", "authorization", "cookie", "setcookie", "credential", "credentials", "privatekey", "accesskey", "secretkey", "verificationcode", "verifycode", "captcha", "otp", "smscode":
		return true
	default:
		return false
	}
}

func redactArbitrary(value any) any {
	encoded, err := common.Marshal(value)
	if err != nil {
		return "已遮住"
	}
	redacted, _, err := redactJSONRaw(encoded)
	if err != nil {
		return "已遮住"
	}
	return json.RawMessage(redacted)
}

func truncateRunes(value string, limit int) string {
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return string(runes[:limit]) + "…[已截断]"
}

func halveUTF8Bytes(value string) string {
	if len(value) <= 1 {
		return ""
	}
	cut := len(value) / 2
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}

func truncateUTF8Bytes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	suffix := "…[已截断]"
	if limit <= len(suffix) {
		return truncateUTF8Bytes(suffix, limit)
	}
	cut := limit - len(suffix)
	for cut > 0 && cut < len(value) && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + suffix
}
