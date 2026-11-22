package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/ravenmk2/antspace/internal/platform/config"
	"github.com/ravenmk2/antspace/internal/platform/password"
)

type fakeDB struct {
	mu                             sync.Mutex
	instance                       *Instance
	seed                           *Seed
	sandboxUsed                    bool
	schema, tables, emptyOnFailure bool
	failMigrate, failSeed, offline bool
	migrations, seeds, opens       int
	lastMigrationFlag              bool
	wait                           chan struct{}
	entered                        chan struct{}
	afterSeed                      func()
	instanceErr                    error
	checkHook                      func(context.Context) error
}
type fakeHandle struct {
	db        *fakeDB
	migration bool
}

func (f *fakeDB) connect(_ config.Database, migration bool) (Backend, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opens++
	f.lastMigrationFlag = migration
	return &fakeHandle{f, migration}, nil
}
func (f *fakeHandle) Check(ctx context.Context, empty bool) error {
	if f.db.checkHook != nil {
		if err := f.db.checkHook(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	if f.db.offline {
		return errors.New("offline")
	}
	if empty && (f.db.schema || f.db.tables) {
		return errors.New("not empty")
	}
	return nil
}
func (f *fakeHandle) Lock(context.Context) (func(), error) { return func() {}, nil }
func (f *fakeHandle) Migrate(context.Context) error {
	if f.db.entered != nil {
		close(f.db.entered)
		<-f.db.wait
	}
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	f.db.migrations++
	if f.db.failMigrate {
		f.db.tables = !f.db.emptyOnFailure
		return errors.New("partial DDL")
	}
	f.db.schema = true
	f.db.tables = true
	return nil
}
func (f *fakeHandle) SchemaReady(context.Context) error {
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	if !f.db.schema {
		return ErrIncompleteSchema
	}
	return nil
}
func (f *fakeHandle) Seed(_ context.Context, s Seed) error {
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	if f.db.failSeed {
		return errors.New("seed failed")
	}
	f.db.seeds++
	f.db.seed = &s
	f.db.instance = &Instance{s.InstallationID, append([]byte(nil), s.Fingerprint...), 42}
	if f.db.afterSeed != nil {
		f.db.afterSeed()
	}
	return nil
}
func (f *fakeHandle) SandboxInUse(context.Context) (bool, error) { return f.db.sandboxUsed, nil }
func (f *fakeHandle) Instance(context.Context) (*Instance, error) {
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	if f.db.instanceErr != nil {
		return nil, f.db.instanceErr
	}
	if f.db.instance == nil {
		return nil, nil
	}
	v := *f.db.instance
	return &v, nil
}
func (f *fakeHandle) Close() error { return nil }

func runtime(t *testing.T) config.Runtime {
	t.Helper()
	r := config.Runtime{DataDir: t.TempDir(), Server: config.Server{Listen: "127.0.0.1:0", PublicURL: "http://localhost:8080", TrustedProxies: []string{}}}
	r.Install.Password = new("install-secret")
	return r
}
func newService(t *testing.T, r config.Runtime, db *fakeDB) *Service {
	t.Helper()
	s, err := New(context.Background(), r, db.connect)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
func validRequest() Request {
	return Request{InstallPassword: "install-secret", Site: Site{"开发协作", "Asia/Shanghai"}, Founder: Founder{Username: "founder", DisplayName: "创始人", Email: "founder@example.test", Password: "founder-password"}}
}

func TestFreshInstallPreparesPasswordAndOwnsDataDirectory(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{}
	s := newService(t, r, db)
	if s.Status(context.Background()).State != SetupRequired || db.opens != 1 {
		t.Fatal("fresh boot must check the configured database")
	}
	if !exists(filepath.Join(r.DataDir, "install-password")) || exists(filepath.Join(r.DataDir, "install.lock")) {
		t.Fatal("fresh boot must prepare the password and leave the installation unsealed")
	}
	if _, err := New(context.Background(), r, db.connect); err == nil {
		t.Fatal("second process acquired same data directory")
	}
}

func TestInstallationSeedsOnceAndUsesRuntimeConnection(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{}
	s := newService(t, r, db)
	req := validRequest()
	req.Site.Name = "　 "
	req.Founder.Email = " founder@example.test "
	id, err := s.Install(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status(context.Background()).State != Ready || db.seeds != 1 || db.lastMigrationFlag {
		t.Fatal("installation did not transition to a non-migration connection")
	}
	if db.seed.Site.Name != "" {
		t.Fatal("blank site name was not normalized before seeding")
	}
	if db.seed.Email != "founder@example.test" {
		t.Fatal("founder email was not normalized before seeding")
	}
	if !password.Verify(db.seed.PasswordHash, "founder-password") {
		t.Fatal("founder password was not hashed")
	}
	if db.instance.InstallationID != id || db.instance.FounderID != 42 {
		t.Fatal("incorrect installation identity")
	}
	if exists(filepath.Join(r.DataDir, "install-password")) {
		t.Fatal("password survived installation")
	}
	lock, err := os.ReadFile(filepath.Join(r.DataDir, "install.lock"))
	if err != nil || strings.TrimSpace(string(lock)) != id {
		t.Fatal("completed installation was not locked", err)
	}
	if _, err = s.Install(context.Background(), validRequest()); err == nil || db.seeds != 1 {
		t.Fatal("installation repeated")
	}
}

func TestRestartDoesNotMigrateOrRecreateFounder(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{}
	s := newService(t, r, db)
	if _, err := s.Install(context.Background(), validRequest()); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2 := newService(t, r, db)
	if s2.Status(context.Background()).State != Ready || db.migrations != 1 || db.seeds != 1 {
		t.Fatal("restart modified installed database")
	}
}

func TestPartialFilesNeverBecomeSetupRequired(t *testing.T) {
	for _, name := range []string{"install.lock", "master.key", "config.yaml", "installation.json", "unknown-file"} {
		t.Run(name, func(t *testing.T) {
			r := runtime(t)
			if err := os.WriteFile(filepath.Join(r.DataDir, name), []byte("partial"), 0600); err != nil {
				t.Fatal(err)
			}
			s := newService(t, r, &fakeDB{})
			if s.Status(context.Background()).State != RecoveryRequired || exists(filepath.Join(r.DataDir, "install-password")) {
				t.Fatal("partial installation enabled fresh setup")
			}
		})
	}
}

func TestRandomPasswordSurvivesRestart(t *testing.T) {
	r := runtime(t)
	r.Install.Password = nil
	db := &fakeDB{}
	first := newService(t, r, db)
	p, err := first.installPassword()
	if err != nil || len(p) < 32 {
		t.Fatal("missing random password")
	}
	_ = first.Close()
	r.Install.Password = new("changed")
	next := newService(t, r, db)
	if saved, err := next.installPassword(); err != nil || saved != p {
		t.Fatal("existing password was replaced")
	}
	req := validRequest()
	if _, err = next.Install(context.Background(), req); err == nil || db.seeds != 0 {
		t.Fatal("incorrect password accepted")
	}
	req.InstallPassword = p
	if _, err = next.Install(context.Background(), req); err != nil {
		t.Fatal(err)
	}
}
func TestEmptyInstallationLockStillBlocksWizard(t *testing.T) {
	r := runtime(t)
	if err := os.WriteFile(filepath.Join(r.DataDir, "install.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	db := &fakeDB{}
	s := newService(t, r, db)
	if s.Status(context.Background()).State != RecoveryRequired || db.opens != 0 {
		t.Fatal("existing lock without configuration must skip setup")
	}
	if _, err := s.Install(context.Background(), validRequest()); err == nil || db.opens != 0 {
		t.Fatal("existing lock allowed initialization")
	}
}

func TestNonemptyDatabaseCannotInitializeLocalFiles(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{tables: true}
	s := newService(t, r, db)
	if _, err := s.Install(context.Background(), validRequest()); err == nil {
		t.Fatal("nonempty database was initialized")
	}
	if db.migrations != 0 || db.seeds != 0 || s.Status(context.Background()).State == SetupRequired {
		t.Fatal("failed database check modified installation")
	}
	for _, name := range []string{"config.yaml", "master.key", "installation.json", "install.lock"} {
		if exists(filepath.Join(r.DataDir, name)) {
			t.Fatalf("failed database check created %s", name)
		}
	}
}

func TestNewLocalInstallationArtifactsBlockSetupImmediately(t *testing.T) {
	for _, name := range []string{"config.yaml", "install.lock"} {
		t.Run(name, func(t *testing.T) {
			r := runtime(t)
			db := &fakeDB{}
			s := newService(t, r, db)
			if err := os.WriteFile(filepath.Join(r.DataDir, name), []byte("existing"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Install(context.Background(), validRequest()); err == nil || db.opens != 1 {
				t.Fatal("local state change allowed installation")
			}
			if s.Status(context.Background()).State != RecoveryRequired {
				t.Fatal("existing installation artifacts reopened the wizard")
			}
		})
	}
}

func TestCompletedInstallationBackfillsOnlyMissingLock(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{}
	s := newService(t, r, db)
	id, err := s.Install(context.Background(), validRequest())
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	lockPath := filepath.Join(r.DataDir, "install.lock")
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	s2 := newService(t, r, db)
	lock, err := os.ReadFile(lockPath)
	if err != nil || strings.TrimSpace(string(lock)) != id || s2.Status(context.Background()).State != Ready {
		t.Fatal("healthy installation did not regain its lock", err)
	}
	_ = s2.Close()
	if err := os.WriteFile(lockPath, []byte("foreign-installation\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s3 := newService(t, r, db)
	if s3.Status(context.Background()).State != RecoveryRequired || db.seeds != 1 || db.migrations != 1 {
		t.Fatal("mismatched lock was ignored or caused reinstallation")
	}
	after, _ := os.ReadFile(lockPath)
	if string(after) != "foreign-installation\n" {
		t.Fatal("existing lock was overwritten")
	}
}

func TestLockWriteFailureRetainsCommittedInstallationForRecovery(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{}
	s := newService(t, r, db)
	db.afterSeed = func() {
		if err := os.Mkdir(filepath.Join(r.DataDir, "install.lock"), 0700); err != nil {
			t.Error(err)
		}
	}
	if _, err := s.Install(context.Background(), validRequest()); err == nil {
		t.Fatal("expected installation lock failure")
	}
	if s.Status(context.Background()).State != RecoveryRequired || db.seeds != 1 || !exists(filepath.Join(r.DataDir, "installation.json")) {
		t.Fatal("lock was written before installation data or failure reopened wizard")
	}
	if err := os.Remove(filepath.Join(r.DataDir, "install.lock")); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(context.Background(), RecoveryInput{}); err != nil {
		t.Fatal(err)
	}
	if s.Status(context.Background()).State != Ready || !exists(filepath.Join(r.DataDir, "install.lock")) || db.seeds != 1 {
		t.Fatal("recovery failed to seal installation without reseeding")
	}
}

func TestFailedDDLRetainsOriginalKeyAndRefusesBlindRecovery(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{failMigrate: true}
	s := newService(t, r, db)
	if _, err := s.Install(context.Background(), validRequest()); err == nil {
		t.Fatal("expected DDL failure")
	}
	key, err := os.ReadFile(filepath.Join(r.DataDir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Status(context.Background()).State != RecoveryRequired {
		t.Fatal("failure returned to fresh setup")
	}
	if err = s.Recover(context.Background(), RecoveryInput{Password: "new-password"}); err == nil {
		t.Fatal("partial DDL was replayed")
	}
	after, _ := os.ReadFile(filepath.Join(r.DataDir, "master.key"))
	if string(key) != string(after) || db.migrations != 1 {
		t.Fatal("key replaced or DDL retried")
	}
}

func TestRecoverMigratedButUnseeded(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{failSeed: true}
	s := newService(t, r, db)
	if _, err := s.Install(context.Background(), validRequest()); err == nil {
		t.Fatal("expected seed failure")
	}
	key, _ := os.ReadFile(filepath.Join(r.DataDir, "master.key"))
	db.failSeed = false
	if err := s.Recover(context.Background(), RecoveryInput{}); !errors.Is(err, ErrFounderPasswordRequired) {
		t.Fatal("recovery should require a new password", err)
	}
	if err := s.Recover(context.Background(), RecoveryInput{Email: "other@example.test", Password: "replacement-password"}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(r.DataDir, "master.key"))
	if string(key) != string(after) || db.migrations != 1 || db.seeds != 1 || db.seed.Email != "founder@example.test" || !password.Verify(db.seed.PasswordHash, "replacement-password") {
		t.Fatal("recovery changed identity or failed to resume")
	}
}

func TestRecoverWithLegacyCheckpoint(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{failSeed: true}
	s := newService(t, r, db)
	ctx := t.Context()
	if _, err := s.Install(ctx, validRequest()); err == nil {
		t.Fatal("expected seed failure")
	}
	path := filepath.Join(r.DataDir, ".install", "staging.json")
	var j checkpoint
	if err := readJSON(path, &j); err != nil {
		t.Fatal(err)
	}
	j.Email = ""
	if err := writeJSON(path, j); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(ctx, RecoveryInput{}); !errors.Is(err, ErrFounderEmailRequired) {
		t.Fatal("recovery should require an email for a legacy checkpoint", err)
	}
	input := RecoveryInput{Email: " legacy@example.test ", Password: "replacement-password"}
	if err := s.Recover(ctx, input); err == nil {
		t.Fatal("expected retryable seed failure")
	}
	db.failSeed = false
	if err := s.Recover(ctx, RecoveryInput{Password: input.Password}); err != nil || db.seeds != 1 || db.seed.Email != "legacy@example.test" {
		t.Fatal("recovery did not reuse the persisted email", err)
	}
}

func TestRecoveryMayMigrateOnlyWhenDatabaseIsStillEmpty(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{failMigrate: true, emptyOnFailure: true}
	s := newService(t, r, db)
	if _, err := s.Install(context.Background(), validRequest()); err == nil {
		t.Fatal("expected failure before DDL")
	}
	key, _ := os.ReadFile(filepath.Join(r.DataDir, "master.key"))
	db.failMigrate = false
	if err := s.Recover(context.Background(), RecoveryInput{Password: "replacement-password"}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(r.DataDir, "master.key"))
	if string(key) != string(after) || db.migrations != 2 || db.seeds != 1 || s.Status(context.Background()).State != Ready {
		t.Fatal("empty-schema recovery failed or changed the master key")
	}
}

func TestInstalledFilesWithMissingSchemaRequireRecovery(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{}
	s := newService(t, r, db)
	if _, err := s.Install(context.Background(), validRequest()); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	db.schema = false
	s2 := newService(t, r, db)
	if s2.Status(context.Background()).State != RecoveryRequired || db.migrations != 1 {
		t.Fatal("missing schema was treated as a fresh installation or replayed")
	}
}

func TestRecoverCommittedSeedWithoutDuplicatingFounder(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{}
	s := newService(t, r, db)
	db.afterSeed = func() {
		if err := os.Mkdir(filepath.Join(r.DataDir, "installation.json"), 0700); err != nil {
			t.Error(err)
		}
	}
	if _, err := s.Install(context.Background(), validRequest()); err == nil {
		t.Fatal("expected final configuration write failure")
	}
	if db.seeds != 1 {
		t.Fatal("seed was not committed before injected failure")
	}
	if err := os.Remove(filepath.Join(r.DataDir, "installation.json")); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(context.Background(), RecoveryInput{}); err != nil {
		t.Fatal(err)
	}
	if db.seeds != 1 || s.Status(context.Background()).State != Ready {
		t.Fatal("recovery duplicated the founder")
	}
}

func TestDatabaseOutageAndIdentityMismatchDoNotReinstall(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{}
	s := newService(t, r, db)
	if _, err := s.Install(context.Background(), validRequest()); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	db.offline = true
	s2 := newService(t, r, db)
	if s2.Status(context.Background()).State != Unavailable {
		t.Fatal("outage did not remain installed")
	}
	_ = s2.Close()
	db.offline = false
	db.instance.InstallationID = "different-installation"
	s3 := newService(t, r, db)
	if s3.Status(context.Background()).State != RecoveryRequired {
		t.Fatal("foreign database accepted")
	}
}

func TestStatusProbeSurvivesCallerCancellation(t *testing.T) {
	db := &fakeDB{}
	s := newService(t, runtime(t), db)
	if _, err := s.Install(context.Background(), validRequest()); err != nil {
		t.Fatal(err)
	}
	for _, during := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		if !during {
			cancel()
		}
		db.checkHook = func(probe context.Context) error {
			cancel()
			deadline, ok := probe.Deadline()
			if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Second {
				t.Error("shared health probe must have its own bounded deadline")
			}
			return probe.Err()
		}
		s.lastProbe = time.Time{}
		if got := s.Status(ctx).State; got != Ready {
			t.Fatalf("client cancellation changed installation state: %s", got)
		}
		cancel()
	}
	db.checkHook = nil
	db.offline = true
	s.lastProbe = time.Time{}
	if s.Status(context.Background()).State != Unavailable {
		t.Fatal("real database failure must still mark the installation unavailable")
	}
	db.offline = false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.lastProbe = time.Time{}
	if s.Status(ctx).State != Ready {
		t.Fatal("a cancelled caller prevented recovery of a healthy installation")
	}
}

func TestTransientIdentityReadFailureRemainsRecoverable(t *testing.T) {
	db := &fakeDB{}
	s := newService(t, runtime(t), db)
	if _, err := s.Install(context.Background(), validRequest()); err != nil {
		t.Fatal(err)
	}
	db.offline = true
	s.lastProbe = time.Time{}
	if s.Status(context.Background()).State != Unavailable {
		t.Fatal("database outage was not detected")
	}
	db.offline = false
	db.instanceErr = context.DeadlineExceeded
	s.lastProbe = time.Time{}
	if s.Status(context.Background()).State != Unavailable {
		t.Fatal("a failed identity read is not evidence of an identity mismatch")
	}
	db.instanceErr = nil
	s.lastProbe = time.Time{}
	if s.Status(context.Background()).State != Ready || db.seeds != 1 {
		t.Fatal("transient identity read failure did not recover without reinstallation")
	}
}

func TestConcurrentInstallRefused(t *testing.T) {
	r := runtime(t)
	db := &fakeDB{entered: make(chan struct{}), wait: make(chan struct{})}
	s := newService(t, r, db)
	finished := make(chan error, 1)
	go func() { _, err := s.Install(context.Background(), validRequest()); finished <- err }()
	select {
	case <-db.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("installation never reached migration")
	}
	if _, err := s.Install(context.Background(), validRequest()); err == nil {
		t.Fatal("concurrent installation accepted")
	}
	close(db.wait)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestBackendOwnershipAcrossRestarts(t *testing.T) {
	r := runtime(t)
	r.Sandbox = &config.Sandbox{Type: "opensandbox", Endpoint: "https://first", APIKey: "old"}
	db := &fakeDB{}
	svc := newService(t, r, db)
	if _, err := svc.Install(context.Background(), validRequest()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		endpoint, key, state string
		inUse                bool
		generation           uint64
	}{
		{"https://first", "rotated", "normal", true, 1},
		{"https://second", "second", "blocked", true, 1},
		{"", "", "unconfigured", true, 1},
		{"https://first", "rotated", "normal", true, 1},
		{"https://second", "second", "normal", false, 2},
	} {
		_ = svc.Close()
		r.Sandbox = nil
		if tc.endpoint != "" {
			r.Sandbox = &config.Sandbox{Type: "opensandbox", Endpoint: tc.endpoint, APIKey: tc.key}
		}
		db.sandboxUsed = tc.inUse
		svc = newService(t, r, db)
		c, err := svc.SandboxConnection()
		if err != nil || c.MaintenanceState != tc.state || c.BackendGeneration != tc.generation || c.APIKey != tc.key {
			t.Fatal("unexpected backend ownership", tc.state, err)
		}
	}
}
