package runengine

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

// sqliteDB 只用于把聊天热路径上 Postgres 专有的写法换成 SQLite 能执行的句子。
// Postgres 分支不进这里，发出去的 SQL 与原来逐字相同。
func sqliteDB(db *gorm.DB) bool {
	return db != nil && db.Dialector != nil && db.Dialector.Name() == "sqlite"
}

func sqlForUpdate(db *gorm.DB) string {
	if sqliteDB(db) {
		return ""
	}
	return " FOR UPDATE"
}

func sqlForShare(db *gorm.DB) string {
	if sqliteDB(db) {
		return ""
	}
	return " FOR SHARE"
}

// sqlLeaseUntil 是租约到期时刻的表达式和它的参数。
// Postgres 仍是 now() + make_interval(secs => ?)，参数是秒数的浮点。
// SQLite 没有 make_interval，改成 datetime('now', '+N seconds')，参数是这段修饰语。
func sqlLeaseUntil(db *gorm.DB, ttl time.Duration) (string, any) {
	if sqliteDB(db) {
		secs := int64(ttl / time.Second)
		if ttl%time.Second != 0 {
			secs++
		}
		if secs < 1 {
			secs = 1
		}
		return "datetime('now', ?)", fmt.Sprintf("+%d seconds", secs)
	}
	return "now() + make_interval(secs => ?)", ttl.Seconds()
}

// sqlBool 同时接 Postgres 的 bool 和 SQLite 的 0/1。
// 聊天状态查询把 `lease_until > now()` 扫进这个字段。
type sqlBool bool

func (b *sqlBool) Scan(v any) error {
	switch t := v.(type) {
	case bool:
		*b = sqlBool(t)
	case int64:
		*b = t != 0
	case int32:
		*b = t != 0
	case int:
		*b = t != 0
	case []byte:
		*b = string(t) == "1" || string(t) == "t" || string(t) == "true"
	case string:
		*b = t == "1" || t == "t" || t == "true"
	case nil:
		*b = false
	default:
		return fmt.Errorf("scan bool from %T", v)
	}
	return nil
}
