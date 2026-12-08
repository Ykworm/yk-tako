// 本文件：把厂商目录与指纹算法里「宿主要用的那一小块」导出去。
//
// 为什么要有这个文件：模型配置面（doc/109 M4）要问两件事——
//   ① 某个厂商在不在目录里，它的密钥环境变量名叫什么；
//   ② 一把密钥的短指纹是多少。
// 这两样本来是包内私有函数。子仓的 modelconfig 包不认 tako 的任何包（边界脚本是硬规则），
// 所以它们只能由宿主递进去——宿主用这里的导出函数递。
//
// **不许另发明一个哈希**：指纹算法就是 modelregistry.go 里那个 keyFingerprint
// （sha256 前 6 字节的十六进制，12 位）。
package config

// KeyFingerprint 是一把密钥的短指纹：sha256 前 6 字节的十六进制（12 位）。
// 空密钥返回空串。日志、验收与读接口只看它，不看密钥本身。
func KeyFingerprint(key string) string {
	return keyFingerprint(key)
}

// ProviderPresetByID 按 id 查厂商目录。目录里没有这家厂商时 ok=false。
func ProviderPresetByID(id string) (ProviderPreset, bool) {
	return findPreset(id)
}

// EnvToken 把厂商 id 转成环境变量里的大写下划线形式。
func EnvToken(providerID string) string {
	return envToken(providerID)
}
