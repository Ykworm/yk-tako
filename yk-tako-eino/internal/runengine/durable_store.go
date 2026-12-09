package runengine

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	gosqlite "github.com/glebarez/go-sqlite"
	gormsqlite "github.com/glebarez/sqlite"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/sys/unix"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func init() {
	// 聊天 SQL 里写死了 now()。SQLite 没有这个函数，补一个 UTC 的 'YYYY-MM-DD HH:MM:SS'，
	// 和 datetime('now') 的文本顺序一致，租约比较才能按时间先后排。
	gosqlite.MustRegisterScalarFunction("now", 0, func(_ *gosqlite.FunctionContext, _ []driver.Value) (driver.Value, error) {
		return time.Now().UTC().Format("2006-01-02 15:04:05"), nil
	})
}

// OpenDurableStore 打开一份本机 SQLite，不连接 Postgres，也不连接 Redis。
// statePath 不能落在 workspace 里面：作业目录会随项目被删，状态文件不能跟着被删。
// 同一份状态文件同时只允许一个进程写。第二个进程拿不到锁，直接返回错误。
func OpenDurableStore(statePath, workspace string, ttl, leaseTTL time.Duration) (*Store, error) {
	abs, err := filepath.Abs(statePath)
	if err != nil {
		return nil, fmt.Errorf("durable state: %w", err)
	}
	if workspace != "" {
		ws, err := filepath.Abs(workspace)
		if err != nil {
			return nil, fmt.Errorf("durable workspace: %w", err)
		}
		rel, err := filepath.Rel(ws, abs)
		if err != nil {
			return nil, fmt.Errorf("durable state: %w", err)
		}
		if rel == "." || !strings.HasPrefix(rel, "..") {
			return nil, fmt.Errorf("durable state %s 在作业目录 %s 里面", abs, ws)
		}
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, fmt.Errorf("durable state dir: %w", err)
	}
	lock, err := os.OpenFile(abs+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("durable lock: %w", err)
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, fmt.Errorf("durable state %s 已经有进程在用", abs)
		}
		return nil, fmt.Errorf("durable lock: %w", err)
	}
	dsn := abs + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	db, err := gorm.Open(gormsqlite.Open(dsn), &gorm.Config{
		TranslateError: true,
		Logger:         logger.Default.LogMode(logger.Warn),
	})
	if err != nil {
		_ = unix.Flock(int(lock.Fd()), unix.LOCK_UN)
		_ = lock.Close()
		return nil, fmt.Errorf("durable open: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		_ = unix.Flock(int(lock.Fd()), unix.LOCK_UN)
		_ = lock.Close()
		return nil, fmt.Errorf("durable db: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := migrateDurable(db); err != nil {
		_ = sqlDB.Close()
		_ = unix.Flock(int(lock.Fd()), unix.LOCK_UN)
		_ = lock.Close()
		return nil, err
	}
	return &Store{db: db, ttl: ttl, leaseTTL: leaseTTL, stateLock: lock}, nil
}

func (s *Store) releaseStateLock() {
	if s == nil || s.stateLock == nil {
		return
	}
	_ = unix.Flock(int(s.stateLock.Fd()), unix.LOCK_UN)
	_ = s.stateLock.Close()
	s.stateLock = nil
}

// migrateDurable 只建聊天这一场要用的表。不走 autoMigrate：那条路会建 Flow、记忆和编排的表。
func migrateDurable(db *gorm.DB) error {
	if err := db.AutoMigrate(
		&User{},
		&Tenant{},
		&TenantMember{},
		&RefreshToken{},
		// durable 模式同样挂 auth 面（Login/Logout/me 走 Cookie 会话），web_sessions 必须在。
		&WebSession{},
		&TenantUsageDaily{},
		&TenantSetting{},
		&AgentDefault{},
		&TenantAgent{},
		&AgentTask{},
		&Workspace{},
		&Session{},
		&Run{},
		&RunModelMessage{},
		&RunlogEntry{},
		&RunJournal{},
		&RunQuestion{},
		&durableLiveFrame{},
		&durableEpoch{},
		// 租户供应商配置与网络工具（doc/111 M2/M5）：durable 形态同样建（幂等）。
		&TenantProvider{},
		&TenantWebTool{},
		// 租户网关连接与代配 VK 映射（doc/112 M1/M3）。
		&TenantGateway{},
		&TenantGatewayKey{},
	); err != nil {
		return fmt.Errorf("durable migrate: %w", err)
	}
	// 聊天起手要读常驻记忆。表是空的，不抽取、不召回，只让这一读得到「没有笔记」而不是缺表。
	// schema 空：SQLite 把带点的表名当成附加库。
	if ApplyDurableMemorySchema != nil {
		if err := ApplyDurableMemorySchema(db); err != nil {
			return fmt.Errorf("durable memory schema: %w", err)
		}
	}
	if ApplyDurableMemoryViews != nil {
		if err := ApplyDurableMemoryViews(db); err != nil {
			return fmt.Errorf("durable memory views: %w", err)
		}
	}
	if ApplyDurableModelConfigSchema != nil {
		if err := ApplyDurableModelConfigSchema(db); err != nil {
			return fmt.Errorf("durable model config schema: %w", err)
		}
	}
	// 组织两格的存量搬家（doc/109 §5.4，施工包 M9）：durable 形态同样搬（幂等）。
	if err := migrateOrgModelSlotsFromRuntimeConfig(db); err != nil {
		return fmt.Errorf("durable org model slots migration: %w", err)
	}
	// 模型调用日志那张表（doc/109 M7）：durable 形态也要建（向量臂不在，调用日志在）。
	if ApplyDurableCallLogSchema != nil {
		if err := ApplyDurableCallLogSchema(db); err != nil {
			return fmt.Errorf("durable call log schema: %w", err)
		}
	}
	// GORM 的 where 标签在 SQLite 上不一定会带出部分索引。没有 WHERE，
	// 一场已经结束的 run 也会占住会话，下一句发不出去。
	if err := ensurePartialUnique(db, "one_live_run_per_session",
		`CREATE UNIQUE INDEX one_live_run_per_session ON runs(session_id) WHERE status = 'running'`); err != nil {
		return err
	}
	if err := ensurePartialUnique(db, "one_default_workspace_per_user",
		`CREATE UNIQUE INDEX one_default_workspace_per_user ON workspaces(tenant_id, user_id) WHERE is_default = 1`); err != nil {
		return err
	}
	return nil
}

func ensurePartialUnique(db *gorm.DB, name, create string) error {
	var sqlText string
	if err := db.Raw(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&sqlText).Error; err != nil {
		return err
	}
	if strings.Contains(strings.ToLower(sqlText), "where") {
		return nil
	}
	if sqlText != "" {
		if err := db.Exec(`DROP INDEX IF EXISTS ` + name).Error; err != nil {
			return err
		}
	}
	return db.Exec(create).Error
}

// SeedDurableOperator 保证这份库里有一个本机操作者、他的个人租户，以及默认项目。
// 邮箱已经在库里时不改密码。邮箱或密码为空由调用方拒绝，这里不再打日志。
func (s *Store) SeedDurableOperator(ctx context.Context, email, password string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || password == "" {
		return fmt.Errorf("durable operator email and password are required")
	}
	var found []User
	if err := s.db.WithContext(ctx).Where("email = ?", email).Limit(1).Find(&found).Error; err != nil {
		return err
	}
	var user User
	if len(found) == 0 {
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		user, _, _, err = s.Signup(ctx, email, string(hash))
		if err != nil {
			return err
		}
	} else {
		user = found[0]
	}
	if user.DefaultTenantID == nil || *user.DefaultTenantID == "" {
		return fmt.Errorf("durable operator %s has no tenant", email)
	}
	_, err := s.EnsureDefaultWorkspace(ctx, *user.DefaultTenantID, user.ID)
	return err
}
