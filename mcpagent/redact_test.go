package mcpagent

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedactTextSecrets(t *testing.T) {
	value := "Authorization: Bearer abc123 X-Api-Key: api-secret Cookie: sid=secret; other=hidden " +
		"https://user:pass@example.com/path?token=url-secret&sig=signature " +
		"sk-abcdefghijklmnop ark-abcdefghijklmnop 13800138000 verification_code=123456 验证码：654321"
	redacted := RedactText(value)
	containsNone(t, redacted, "abc123", "api-secret", "sid=secret", "other=hidden", "user:pass", "url-secret", "signature", "sk-abcdefghijklmnop", "ark-abcdefghijklmnop", "13800138000", "123456", "654321")
	assert.Contains(t, redacted, "已遮住")
}

func TestRedactBodyJSONAndBase64(t *testing.T) {
	redacted := RedactBody(`{"password":"secret","nested":{"api_key":"key"},"message":"data:image/png;base64,` + repeatString("A", 200) + `"}`)
	containsNone(t, redacted, `"secret"`, `"key"`, repeatString("A", 128))
	assert.Contains(t, redacted, "已遮住")
	assert.Contains(t, redacted, "已折叠")

	var decoded map[string]any
	require.NoError(t, common.UnmarshalJsonStr(redacted, &decoded))
	assert.Equal(t, "已遮住", decoded["password"])
}

func TestRedactBodyPreservesLargeNumbersAndHandlesUnclosedJSON(t *testing.T) {
	redacted := RedactBody(`{"id":900719925474099312345,"token":"secret"}`)
	assert.Contains(t, redacted, "900719925474099312345")
	assert.NotContains(t, redacted, "secret")

	unclosed := RedactBody(`{"password":"secret-never-closed`)
	assert.NotContains(t, unclosed, "secret-never-closed")
	assert.Contains(t, unclosed, "已遮住")
}

func TestRedactBodyPreservesNestedTextAboveLogLimit(t *testing.T) {
	redacted, truncated := RedactBodyWithStatus(`{"message":"` + strings.Repeat("!", 70000) + `"}`)
	assert.False(t, truncated)
	assert.Greater(t, len(redacted), 65536)
}

func TestRedactBodyPreservesLargePlainText(t *testing.T) {
	redacted, truncated := RedactBodyWithStatus(strings.Repeat("中", 30000))
	assert.False(t, truncated)
	assert.Greater(t, len(redacted), 65536)
	assert.True(t, utf8.ValidString(redacted))
}

func TestRedactBodyTruncatesAboveSafetyLimit(t *testing.T) {
	_, truncated := RedactBodyWithStatus(strings.Repeat("!", (1<<20)+1))
	assert.True(t, truncated)
}

func TestRedactTextTruncatesOnUTF8Boundary(t *testing.T) {
	redacted := RedactText(strings.Repeat("中", 3000))
	assert.LessOrEqual(t, len(redacted), 4096)
	assert.True(t, utf8.ValidString(redacted))
}

func repeatString(value string, count int) string {
	return strings.Repeat(value, count)
}
