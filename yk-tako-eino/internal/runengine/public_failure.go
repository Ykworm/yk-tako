package runengine

import (
	"strings"
)

// publicFailureMessage 把上游错误收成可给用户看的一句：保留厂商拒因（如 401／
// Authentication Fails），抹掉 secrets，截断换行。空则返回空串，调用方自行决定退回语。
func publicFailureMessage(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	msg = strings.ReplaceAll(strings.ReplaceAll(msg, "\n", " "), "\r", " ")
	for _, secret := range secrets {
		if secret != "" && strings.Contains(msg, secret) {
			msg = strings.ReplaceAll(msg, secret, "[redacted]")
		}
	}
	msg = strings.TrimSpace(msg)
	if msg == "" || msg == "[redacted]" {
		return ""
	}
	if len(msg) > 512 {
		msg = msg[:512]
	}
	return msg
}
