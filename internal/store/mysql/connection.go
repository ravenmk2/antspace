package mysql

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	driver "github.com/go-sql-driver/mysql"
	"github.com/jmoiron/sqlx"
	"github.com/pressly/goose/v3"
	"github.com/ravenmk2/antspace/internal/modules/install"
	"github.com/ravenmk2/antspace/internal/modules/settings"
	"github.com/ravenmk2/antspace/internal/platform/config"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
	"github.com/ravenmk2/antspace/internal/platform/workqueue"
	"github.com/ravenmk2/antspace/internal/store/migrations"
)

type Store struct {
	*workqueue.Signals
	releaseSignals             func()
	db                         *sqlx.DB
	name                       string
	jobsChanged, eventsChanged workqueue.Signal
}
type silentLogger struct{}

func (silentLogger) Print(...any) {}

func Open(d config.Database, migration bool) (install.Backend, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	cfg := driver.NewConfig()
	cfg.User = d.Username
	cfg.Passwd = d.Password
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(d.Host, strconv.Itoa(d.Port))
	cfg.DBName = d.Name
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.Timeout = 5 * time.Second
	cfg.ReadTimeout = 15 * time.Second
	cfg.WriteTimeout = 15 * time.Second
	cfg.Params = map[string]string{"time_zone": "'+00:00'"}
	cfg.Collation = "utf8mb4_0900_ai_ci"
	cfg.MultiStatements = migration
	cfg.Logger = silentLogger{}
	if d.TLSMode == "verify_identity" {
		cfg.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: d.Host}
		if d.CAFile != "" {
			pem, err := os.ReadFile(d.CAFile)
			if err != nil {
				return nil, errors.New("cannot read database CA")
			}
			pool, err := x509.SystemCertPool()
			if err != nil {
				pool = x509.NewCertPool()
			}
			if !pool.AppendCertsFromPEM(pem) {
				return nil, errors.New("invalid database CA")
			}
			cfg.TLS.RootCAs = pool
		}
	}
	connector, err := driver.NewConnector(cfg)
	if err != nil {
		return nil, errors.New("invalid database connection configuration")
	}
	db := sqlx.NewDb(sql.OpenDB(connector), "mysql")
	const poolSize = 12
	db.SetMaxOpenConns(poolSize)
	// Concurrent maintenance scans can use the whole pool on the same tick.
	db.SetMaxIdleConns(poolSize)
	db.SetConnMaxIdleTime(time.Minute)
	db.SetConnMaxLifetime(3 * time.Minute)
	signals, release := acquireSignals(cfg.Addr + "/" + cfg.DBName)
	return &Store{
		db: db, name: d.Name, Signals: signals, releaseSignals: sync.OnceFunc(release),
		jobsChanged: signals.WorkSignal(workqueue.Jobs), eventsChanged: signals.WorkSignal(workqueue.Events),
	}, nil
}
func (s *Store) Close() error {
	err := s.db.Close()
	s.releaseSignals()
	return err
}

type schemaSignals struct {
	signals workqueue.Signals
	users   int
}

var openSchemas = struct {
	sync.Mutex
	entries map[string]*schemaSignals
}{entries: make(map[string]*schemaSignals)}

// Overlapping store handles for the same schema share commit notifications.
func acquireSignals(key string) (*workqueue.Signals, func()) {
	openSchemas.Lock()
	entry := openSchemas.entries[key]
	if entry == nil {
		entry = &schemaSignals{}
		openSchemas.entries[key] = entry
	}
	entry.users++
	openSchemas.Unlock()
	return &entry.signals, func() {
		openSchemas.Lock()
		defer openSchemas.Unlock()
		entry.users--
		if entry.users == 0 {
			delete(openSchemas.entries, key)
		}
	}
}

var versionPattern = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)

func CompatibleVersion(version string) bool {
	if strings.Contains(strings.ToLower(version), "mariadb") {
		return false
	}
	m := versionPattern.FindStringSubmatch(version)
	if len(m) != 4 {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	return major == 8 && (minor > 0 || patch >= 17)
}
func (s *Store) Check(ctx context.Context, empty bool) error {
	if err := s.db.PingContext(ctx); err != nil {
		return httpx.E(503, "DATABASE_UNAVAILABLE", "无法连接数据库，请检查部署配置")
	}
	var version string
	if err := s.db.GetContext(ctx, &version, "SELECT VERSION()"); err != nil {
		return err
	}
	if !CompatibleVersion(version) {
		return httpx.E(422, "DATABASE_INCOMPATIBLE", "需要 MySQL 8.0.17 及以上的 8.x 版本")
	}
	var charset string
	if err := s.db.GetContext(ctx, &charset, "SELECT DEFAULT_CHARACTER_SET_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = DATABASE()"); err != nil {
		return err
	}
	if charset != "utf8mb4" {
		return httpx.E(422, "DATABASE_INCOMPATIBLE", "数据库字符集必须为 utf8mb4")
	}
	if empty {
		var count int
		if err := s.db.GetContext(ctx, &count, "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE()"); err != nil {
			return err
		}
		if count != 0 {
			return httpx.E(409, "DATABASE_NOT_EMPTY", "安装需要专用的空数据库")
		}
	}
	return nil
}

func (s *Store) Lock(ctx context.Context) (func(), error) {
	c, err := s.db.Connx(ctx)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(s.name))
	name := "antspace:install:" + hex.EncodeToString(digest[:16])
	var locked sql.NullInt64
	err = c.GetContext(ctx, &locked, "SELECT GET_LOCK(?, 0)", name)
	if err != nil || !locked.Valid || locked.Int64 != 1 {
		_ = c.Close()
		return nil, httpx.E(409, "INSTALL_IN_PROGRESS", "数据库正在初始化")
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = c.ExecContext(ctx, "SELECT RELEASE_LOCK(?)", name)
		_ = c.Close()
	}, nil
}

func (s *Store) migrationProvider() (*goose.Provider, error) {
	return goose.NewProvider(goose.DialectMySQL, s.db.DB, migrations.FS, goose.WithDisableGlobalRegistry(true), goose.WithLogger(discardGooseLogger{}))
}

func (s *Store) Migrate(ctx context.Context) error {
	p, err := s.migrationProvider()
	if err != nil {
		return err
	}
	current, target, err := p.GetVersions(ctx)
	if err != nil {
		return err
	}
	if current > target {
		return errors.New("database is newer than this executable")
	}
	if err = s.checkMigrationLayout(ctx, current); err != nil {
		return err
	}
	_, err = p.Up(ctx)
	if err != nil {
		return err
	}
	return s.schemaReady(ctx, target)
}

type discardGooseLogger struct{}

func (discardGooseLogger) Printf(string, ...any) {}
func (discardGooseLogger) Fatalf(string, ...any) {}

var errVersionOneLayout = errors.New("migration version 1 contains tables from later migrations; reconcile the schema and migration history before migrating")
var errPreEventsLayout = errors.New("pre-event baseline detected; back up and reconcile schema, resource codes and migration history before migrating")

func (s *Store) checkMigrationLayout(ctx context.Context, version int64) error {
	if version >= 10 {
		var legacy bool
		if err := s.db.GetContext(ctx, &legacy, `SELECT EXISTS(SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='agent') AND NOT EXISTS(SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='event_record')`); err != nil {
			return err
		}
		if legacy {
			return errPreEventsLayout
		}
	}
	if version != 1 {
		return nil
	}
	// The split version 1 contains only platform tables. A monolithic V1
	// contains project, and a partially applied version 2 may contain state tables.
	var overlaps bool
	err := s.db.GetContext(ctx, &overlaps, `SELECT EXISTS (
    SELECT 1 FROM information_schema.TABLES
    WHERE TABLE_SCHEMA=DATABASE() AND TABLE_TYPE='BASE TABLE' AND TABLE_NAME IN ('project','state_store','state_entry')
)`)
	if err != nil {
		return err
	}
	if overlaps {
		return errVersionOneLayout
	}
	return nil
}

func (s *Store) SchemaReady(ctx context.Context) error {
	p, err := s.migrationProvider()
	if err != nil {
		return err
	}
	sources := p.ListSources()
	return s.schemaReady(ctx, sources[len(sources)-1].Version)
}

func (s *Store) schemaReady(ctx context.Context, target int64) error {
	var v int64
	err := s.db.GetContext(ctx, &v, "SELECT version_id FROM goose_db_version WHERE is_applied = TRUE ORDER BY id DESC LIMIT 1")
	var databaseError *driver.MySQLError
	if errors.Is(err, sql.ErrNoRows) || errors.As(err, &databaseError) && databaseError.Number == 1146 || err == nil && v == 0 {
		return install.ErrIncompleteSchema
	}
	if err != nil {
		return err
	}
	if v != target {
		if err = s.checkMigrationLayout(ctx, v); err != nil {
			return err
		}
		return fmt.Errorf("database migration version %d does not match target %d", v, target)
	}
	if err = s.userEmailSchemaReady(ctx); err != nil {
		return err
	}
	if err = s.modelsSchemaReady(ctx); err != nil {
		return err
	}
	if err = s.agentsSchemaReady(ctx); err != nil {
		return err
	}
	if err = s.sandboxSchemaReady(ctx); err != nil {
		return err
	}
	if err = s.stateStoreSchemaReady(ctx); err != nil {
		return err
	}
	if err = s.jobsSchemaReady(ctx); err != nil {
		return err
	}
	if err = s.eventsSchemaReady(ctx); err != nil {
		return err
	}
	if err = s.integrationsSchemaReady(ctx); err != nil {
		return err
	}
	var tables int
	if err = s.db.GetContext(ctx, &tables, "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_TYPE='BASE TABLE' AND TABLE_NAME IN ('user','user_password','avatar_file','session','system_setting','system_instance','audit_event','activity','icon_file','project','team','project_member','team_member','project_team','role','role_binding','user_sidebar_preference','user_project_shortcut','user_team_shortcut','service_connection','service_connection_grant','service_connection_gitlab','credential','remote_host','remote_host_key','credential_preference','project_repository','project_label','project_label_target_type','project_label_binding','email_profile','email_sender_name','email_template','email_send_log','sms_profile','sms_template','sms_send_log','dingtalk_robot','dingtalk_app','dingtalk_app_bot','dingtalk_app_group','dingtalk_app_session','dingtalk_app_inbox','dingtalk_app_inbox_attachment','dingtalk_app_reply','user_identification_code','dingtalk_corp_staff')"); err != nil {
		return err
	}
	if tables != 47 {
		return install.ErrIncompleteSchema
	}
	var bindingIndexes int
	if err = s.db.GetContext(ctx, &bindingIndexes, `SELECT COUNT(*) FROM (
        SELECT table_name,index_name,non_unique,GROUP_CONCAT(column_name ORDER BY seq_in_index) fields
        FROM information_schema.statistics WHERE table_schema=DATABASE()
          AND table_name IN ('user_identification_code','dingtalk_corp_staff','dingtalk_app_session','project_label','project_label_target_type','project_label_binding')
        GROUP BY table_name,index_name,non_unique
    ) idx WHERE (table_name,index_name,non_unique,fields) IN (
        ('user_identification_code','PRIMARY',0,'user_id'),('user_identification_code','uq_user_identification_hash',0,'code_hash'),
        ('dingtalk_corp_staff','uq_corp_staff',0,'corp_id,staff_id'),('dingtalk_corp_staff','uq_user_corp',0,'user_id,corp_id'),
        ('dingtalk_app_session','uq_app_session_route',0,'app_id,binding_version,chat_type,conversation_id,sender_staff_id,route_version,staff_binding_id'),
        ('project_label','uq_project_label_code',0,'project_id,code'),
        ('project_label_target_type','PRIMARY',0,'label_id,object_type'),
        ('project_label_binding','PRIMARY',0,'project_id,object_type,object_id,label_id'),
        ('project_label_binding','idx_project_label_binding_label',1,'project_id,label_id,object_type,object_id')
    )`); err != nil {
		return err
	}
	if bindingIndexes != 9 {
		return install.ErrIncompleteSchema
	}
	var publishIndex string
	if err = s.db.GetContext(ctx, &publishIndex, `SELECT COALESCE(GROUP_CONCAT(column_name ORDER BY seq_in_index),'')
FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='activity'
AND index_name='uq_activity_publish' AND non_unique=0`); err != nil {
		return err
	}
	if publishIndex != "source_kind,source_id,scope_kind,scope_id,idempotency_key" {
		return install.ErrIncompleteSchema
	}
	var messageColumns int
	if err = s.db.GetContext(ctx, &messageColumns, `SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND (
 (TABLE_NAME IN ('email_profile','email_template','sms_profile','sms_template','dingtalk_robot') AND COLUMN_NAME IN ('config','config_schema_version','row_version')) OR
 (TABLE_NAME='email_sender_name' AND COLUMN_NAME IN ('id','profile_id','is_default')) OR
 (TABLE_NAME IN ('email_send_log','sms_send_log') AND COLUMN_NAME IN ('test_id','snapshot','status','started_at','finished_at')) OR
 (TABLE_NAME='dingtalk_robot' AND COLUMN_NAME='last_test') OR
 (TABLE_NAME IN ('email_profile','sms_profile','dingtalk_robot') AND COLUMN_NAME IN ('secret_ciphertext','secret_format_version','secret_key_version'))
 )`); err != nil {
		return err
	}
	if messageColumns != 38 {
		return install.ErrIncompleteSchema
	}
	var repoColumns int
	if err = s.db.GetContext(ctx, &repoColumns, "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND ((TABLE_NAME='project' AND COLUMN_NAME IN ('repositories_version','labels_version')) OR (TABLE_NAME='project_repository' AND COLUMN_NAME IN ('repo_id','connection_id','last_synced_at')))"); err != nil {
		return err
	}
	if repoColumns != 5 {
		return install.ErrIncompleteSchema
	}
	var labelColumns int
	if err = s.db.GetContext(ctx, &labelColumns, "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND ((TABLE_NAME='project_label' AND COLUMN_NAME IN ('target_mode','id','project_id','code','name','color','created_by_user_id','created_at','updated_at')) OR (TABLE_NAME='project_label_target_type' AND COLUMN_NAME IN ('label_id','object_type')) OR (TABLE_NAME='project_label_binding' AND COLUMN_NAME IN ('project_id','object_type','object_id','label_id','created_at')))"); err != nil {
		return err
	}
	if labelColumns != 16 {
		return install.ErrIncompleteSchema
	}
	// Validate the baseline shape as well as its version number.
	var configColumns int
	if err = s.db.GetContext(ctx, &configColumns, "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='service_connection' AND ((COLUMN_NAME='config' AND DATA_TYPE='json' AND IS_NULLABLE='NO') OR (COLUMN_NAME='config_schema_version' AND DATA_TYPE='bigint' AND IS_NULLABLE='NO'))"); err != nil {
		return err
	}
	if configColumns != 2 {
		return install.ErrIncompleteSchema
	}
	var webhookColumns int
	if err = s.db.GetContext(ctx, &webhookColumns, "SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='service_connection_gitlab' AND COLUMN_NAME IN ('webhook_enabled','webhook_verification_method','webhook_secret_ciphertext','webhook_secret_format_version','webhook_secret_key_version','webhook_version','webhook_last_receipt','webhook_updated_at')"); err != nil {
		return err
	}
	if webhookColumns != 8 {
		return install.ErrIncompleteSchema
	}
	var remoteColumns int
	if err = s.db.GetContext(ctx, &remoteColumns, `SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND ((TABLE_NAME='remote_host' AND COLUMN_NAME IN ('host','port','config_version','credentials_version')) OR (TABLE_NAME='remote_host_key' AND COLUMN_NAME IN ('host_id','algorithm','public_key','fingerprint_sha256','trusted_by_user_id','trusted_at')) OR (TABLE_NAME='credential_preference' AND COLUMN_NAME IN ('id','resource_kind','resource_id','scope_kind','scope_id','credential_id')))`); err != nil {
		return err
	}
	if remoteColumns != 16 {
		return install.ErrIncompleteSchema
	}
	instance, err := s.Instance(ctx)
	if err != nil {
		if errors.As(err, &databaseError) && databaseError.Number == 1146 {
			return install.ErrIncompleteSchema
		}
		return err
	}
	if instance != nil {
		var rows []struct {
			Name    string `db:"name"`
			Value   []byte `db:"value"`
			Version uint64 `db:"row_version"`
		}
		if err = s.db.SelectContext(ctx, &rows, "SELECT name,value,row_version FROM system_setting WHERE name IN ('site.name','site.timezone','auth.registration_enabled','auth.session_ttl_days') ORDER BY name"); err != nil {
			return err
		}
		entries := make([]settings.Entry, 0, len(rows))
		for _, row := range rows {
			entries = append(entries, settings.Entry{Name: row.Name, Value: row.Value, Version: row.Version})
		}
		if _, err = settings.Parse(entries); err != nil {
			return errors.New("required system settings are invalid")
		}
	}
	return nil
}
func (s *Store) Instance(ctx context.Context) (*install.Instance, error) {
	var i install.Instance
	err := s.db.GetContext(ctx, &i, "SELECT installation_id, key_fingerprint, founder_user_id FROM system_instance WHERE id=1")
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &i, nil
}

func (s *Store) Seed(ctx context.Context, seed install.Seed) error {
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var count int
	if err = tx.GetContext(ctx, &count, "SELECT COUNT(*) FROM `user`"); err != nil {
		return err
	}
	if count != 0 {
		return errors.New("database already contains users; initialization refused")
	}
	r, err := tx.ExecContext(ctx, "INSERT INTO `user` (username,display_name,email,email_verified_at,role,status,created_at,updated_at) VALUES (?,?,?,?,'admin','active',?,?)", seed.Username, seed.DisplayName, seed.Email, seed.Now, seed.Now, seed.Now)
	if err != nil {
		return err
	}
	id, err := r.LastInsertId()
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO user_sidebar_preference (user_id,updated_at) VALUES (?,?)", id, seed.Now); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO user_password (user_id,password_hash,require_password_change,password_changed_at) VALUES (?,?,FALSE,?)", id, seed.PasswordHash, seed.Now); err != nil {
		return err
	}
	for _, entry := range settings.Defaults(seed.Site.Name, seed.Site.Timezone) {
		if _, err = tx.ExecContext(ctx, "INSERT INTO system_setting (name,value,created_at,updated_at) VALUES (?,CAST(? AS JSON),?,?)", entry.Name, string(entry.Value), seed.Now, seed.Now); err != nil {
			return err
		}
	}

	if _, err = tx.ExecContext(ctx, "INSERT INTO system_instance (id,installation_id,founder_user_id,key_fingerprint,installed_at) VALUES (1,?,?,?,?)", seed.InstallationID, id, seed.Fingerprint, seed.Now); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO audit_event (actor_user_id,actor_type,actor_name,actor_username,action,target_type,target_id,target_label,occurred_at,detail) VALUES (?,'user',?,?,'installation.completed','system',?,?,?,CAST(? AS JSON))", id, seed.DisplayName, seed.Username, seed.InstallationID, seed.Site.Name, seed.Now, `{"master_key_initialized":true}`); err != nil {
		return err
	}
	return tx.Commit()
}
