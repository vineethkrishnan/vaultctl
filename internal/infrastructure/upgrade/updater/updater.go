// SPDX-License-Identifier: AGPL-3.0-or-later

// Package updater replaces the vaultctl server container with a newer image
// and puts the previous container and database back when the new one does
// not come up healthy on the requested version.
package updater

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/vineethkrishnan/vaultctl/internal/infrastructure/dockerapi"
)

var (
	ErrBusy          = errors.New("an upgrade is already running")
	ErrInvalidTarget = errors.New("target version must look like 1.2.3")
	versionRe        = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)
)

const (
	versionLabel   = "org.opencontainers.image.version"
	previousSuffix = "-previous"
	backupsKept    = 5
	floatingTag    = "latest"
	// composeImageLabel is how docker compose remembers which image a
	// container was created from; a stale value makes compose recreate it.
	composeImageLabel = "com.docker.compose.image"
	restoreDumpDir    = "/tmp"
	restoreDumpName   = "vaultctl-restore.dump"
	healthPollPeriod  = 2 * time.Second
	failureLogLines   = 80
)

// Docker is the slice of the engine API the upgrade needs.
type Docker interface {
	InspectContainer(ctx context.Context, name string) (dockerapi.Container, error)
	InspectImage(ctx context.Context, ref string) (dockerapi.Image, error)
	PullImage(ctx context.Context, repo, tag string) error
	TagImage(ctx context.Context, source, repo, tag string) error
	StopContainer(ctx context.Context, id string, timeout time.Duration) error
	StartContainer(ctx context.Context, id string) error
	RenameContainer(ctx context.Context, id, name string) error
	RemoveContainer(ctx context.Context, id string) error
	CreateLike(ctx context.Context, template dockerapi.Container, name, image string, oldImage dockerapi.Image, labelOverrides map[string]string) (string, error)
	Exec(ctx context.Context, id, user string, cmd []string, stdout io.Writer) (int, string, error)
	CopyFile(ctx context.Context, id, dir, name string, content io.Reader, size int64) error
	LogTail(ctx context.Context, id string, lines int) (string, error)
}

type Config struct {
	AppContainer  string
	DBContainer   string
	DataDir       string
	HealthTimeout time.Duration
	StopTimeout   time.Duration
	RunTimeout    time.Duration
}

type Updater struct {
	docker Docker
	cfg    Config
	status *statusStore
	now    func() time.Time
	sleep  func(context.Context, time.Duration) error
}

func New(docker Docker, cfg Config) (*Updater, error) {
	if cfg.HealthTimeout == 0 {
		cfg.HealthTimeout = 3 * time.Minute
	}
	if cfg.StopTimeout == 0 {
		cfg.StopTimeout = 30 * time.Second
	}
	if cfg.RunTimeout == 0 {
		cfg.RunTimeout = 20 * time.Minute
	}
	store, err := openStatusStore(filepath.Join(cfg.DataDir, "status.json"), time.Now)
	if err != nil {
		return nil, err
	}
	return &Updater{docker: docker, cfg: cfg, status: store, now: time.Now, sleep: sleepContext}, nil
}

func (u *Updater) Status() Status {
	return u.status.get()
}

// Start begins an upgrade to target in the background. It returns ErrBusy
// while another one runs.
func (u *Updater) Start(target string) error {
	if !versionRe.MatchString(target) {
		return ErrInvalidTarget
	}
	if err := u.status.begin(target); err != nil {
		return err
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), u.cfg.RunTimeout)
		defer cancel()
		u.run(ctx, target)
	}()
	return nil
}

// run is split into prepare (nothing changed yet, so a failure aborts) and
// swap (the old container is down, so a failure rolls back).
func (u *Updater) run(ctx context.Context, target string) {
	plan, err := u.prepare(ctx, target)
	if err != nil {
		u.status.step("Stopped before changing anything: " + err.Error())
		u.status.finish(StateAborted, err.Error())
		return
	}
	if err := u.stopAndBackup(ctx, &plan); err != nil {
		u.status.step("Stopped before changing anything: " + err.Error())
		if restartErr := u.restartPrevious(ctx, plan); restartErr != nil {
			u.status.finish(StateFailed, fmt.Sprintf("%v; restarting vaultctl %s failed: %v", err, plan.fromVersion, restartErr))
			return
		}
		u.status.finish(StateAborted, err.Error())
		return
	}
	newID, err := u.swap(ctx, plan)
	if err == nil {
		u.status.step(fmt.Sprintf("vaultctl %s is running", target))
		u.status.finish(StateSucceeded, "")
		return
	}
	u.status.step("Upgrade failed: " + err.Error())
	if rollbackErr := u.rollback(ctx, plan, newID); rollbackErr != nil {
		u.status.step("Rollback failed: " + rollbackErr.Error())
		u.status.finish(StateFailed, fmt.Sprintf("%v; rollback failed: %v", err, rollbackErr))
		return
	}
	u.status.step(fmt.Sprintf("Rolled back to vaultctl %s", plan.fromVersion))
	u.status.finish(StateRolledBack, err.Error())
}

type plan struct {
	app         dockerapi.Container
	db          dockerapi.Container
	repo        string
	target      string
	fromVersion string
	oldImage    dockerapi.Image
	newImageID  string
	backupPath  string
	dbUser      string
	dbName      string
}

func (u *Updater) prepare(ctx context.Context, target string) (plan, error) {
	u.status.step("Checking the running server")
	app, err := u.docker.InspectContainer(ctx, u.cfg.AppContainer)
	if err != nil {
		return plan{}, fmt.Errorf("find container %s: %w", u.cfg.AppContainer, err)
	}
	if _, err := u.docker.InspectContainer(ctx, u.cfg.AppContainer+previousSuffix); err == nil {
		return plan{}, fmt.Errorf("container %s%s is left over from an earlier upgrade; remove it once the server is confirmed healthy", u.cfg.AppContainer, previousSuffix)
	}
	oldImage, err := u.docker.InspectImage(ctx, app.Image)
	if err != nil {
		return plan{}, fmt.Errorf("inspect current image: %w", err)
	}
	from := oldImage.Config.Labels[versionLabel]
	u.status.update(func(status *Status) { status.FromVersion = from })
	if from == target {
		return plan{}, fmt.Errorf("already running %s", target)
	}
	repo := imageRepo(app.ConfigImage())
	if app.ConfigImage() != repo+":"+floatingTag {
		return plan{}, fmt.Errorf("the server runs %s; set VAULTCTL_VERSION=%s so docker compose keeps the upgraded version on its next run", app.ConfigImage(), floatingTag)
	}

	u.status.step(fmt.Sprintf("Downloading %s:%s", repo, target))
	if err := u.docker.PullImage(ctx, repo, target); err != nil {
		return plan{}, err
	}
	newImage, err := u.docker.InspectImage(ctx, repo+":"+target)
	if err != nil {
		return plan{}, fmt.Errorf("inspect new image: %w", err)
	}
	if got := newImage.Config.Labels[versionLabel]; got != target {
		return plan{}, fmt.Errorf("image %s:%s reports version %q", repo, target, got)
	}

	db, err := u.docker.InspectContainer(ctx, u.cfg.DBContainer)
	if err != nil {
		return plan{}, fmt.Errorf("find database container %s: %w", u.cfg.DBContainer, err)
	}
	p := plan{
		app: app, db: db, repo: repo, target: target, fromVersion: from,
		oldImage: oldImage, newImageID: newImage.ID,
		dbUser: envValue(db.Env(), "POSTGRES_USER", "postgres"),
	}
	p.dbName = envValue(db.Env(), "POSTGRES_DB", p.dbUser)
	return p, nil
}

// stopAndBackup stops the old server before the dump, so a rollback never
// undoes writes (a revoked session, a changed password) made after it.
func (u *Updater) stopAndBackup(ctx context.Context, p *plan) error {
	u.status.update(func(status *Status) { status.ServerDown = true })
	u.status.step(fmt.Sprintf("Stopping vaultctl %s", p.fromVersion))
	if err := u.docker.StopContainer(ctx, p.app.ID, u.cfg.StopTimeout); err != nil {
		return err
	}
	u.status.step("Backing up the database")
	backupPath, err := u.backup(ctx, *p)
	if err != nil {
		return fmt.Errorf("database backup: %w", err)
	}
	p.backupPath = backupPath
	u.status.update(func(status *Status) { status.Backup = filepath.Base(backupPath) })
	return nil
}

func (u *Updater) restartPrevious(ctx context.Context, p plan) error {
	u.status.step(fmt.Sprintf("Starting vaultctl %s again", p.fromVersion))
	current, err := u.docker.InspectContainer(ctx, p.app.ID)
	if err != nil {
		return err
	}
	if current.Name != u.cfg.AppContainer {
		if err := u.docker.RenameContainer(ctx, p.app.ID, u.cfg.AppContainer); err != nil {
			return fmt.Errorf("rename previous container back: %w", err)
		}
	}
	if err := u.docker.StartContainer(ctx, p.app.ID); err != nil {
		return fmt.Errorf("start previous container: %w", err)
	}
	return u.waitHealthy(ctx, p.app.ID, p.fromVersion)
}

func (u *Updater) backup(ctx context.Context, p plan) (string, error) {
	dir := filepath.Join(u.cfg.DataDir, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("pre-upgrade-%s-%s-to-%s.dump", u.now().UTC().Format("20060102T150405Z"), p.fromVersion, p.target))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // path built from the data dir
	if err != nil {
		return "", err
	}
	code, stderr, err := u.docker.Exec(ctx, p.db.ID, "postgres",
		[]string{"pg_dump", "-U", p.dbUser, "-d", p.dbName, "-Fc"}, file)
	closeErr := file.Close()
	if err == nil && code != 0 {
		err = fmt.Errorf("pg_dump exited %d: %s", code, strings.TrimSpace(stderr))
	}
	if err == nil {
		err = closeErr
	}
	if err == nil {
		if info, statErr := os.Stat(path); statErr != nil || info.Size() == 0 {
			err = errors.New("pg_dump produced an empty file")
		}
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	pruneBackups(dir, backupsKept, path)
	return path, nil
}

func (u *Updater) swap(ctx context.Context, p plan) (string, error) {
	if err := u.docker.RenameContainer(ctx, p.app.ID, u.cfg.AppContainer+previousSuffix); err != nil {
		return "", err
	}
	u.status.step(fmt.Sprintf("Starting vaultctl %s", p.target))
	if err := u.docker.TagImage(ctx, p.repo+":"+p.target, p.repo, floatingTag); err != nil {
		return "", err
	}
	newID, err := u.docker.CreateLike(ctx, p.app, u.cfg.AppContainer, p.app.ConfigImage(), p.oldImage,
		map[string]string{composeImageLabel: p.newImageID})
	if err != nil {
		return "", err
	}
	if err := u.docker.StartContainer(ctx, newID); err != nil {
		return newID, err
	}
	u.status.step("Waiting for the new version to report healthy")
	if err := u.waitHealthy(ctx, newID, p.target); err != nil {
		return newID, err
	}
	u.status.step("Removing the previous container")
	if err := u.docker.RemoveContainer(ctx, p.app.ID); err != nil {
		u.status.step("Could not remove the previous container: " + err.Error())
	}
	return newID, nil
}

func (u *Updater) rollback(ctx context.Context, p plan, newID string) error {
	if newID != "" {
		if logs, err := u.docker.LogTail(ctx, newID, failureLogLines); err == nil {
			u.status.update(func(status *Status) { status.FailureLog = logs })
		}
		u.status.step(fmt.Sprintf("Removing the failed vaultctl %s container", p.target))
		if err := u.docker.RemoveContainer(ctx, newID); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			return fmt.Errorf("remove new container: %w", err)
		}
	}
	if err := u.docker.TagImage(ctx, p.oldImage.ID, p.repo, floatingTag); err != nil {
		return fmt.Errorf("point %s:%s back at vaultctl %s: %w", p.repo, floatingTag, p.fromVersion, err)
	}
	u.status.step("Restoring the database from the pre-upgrade backup")
	if err := u.restore(ctx, p); err != nil {
		return fmt.Errorf("restore database: %w", err)
	}
	return u.restartPrevious(ctx, p)
}

// restore keeps the database the failed version touched under a new name
// until the dump is fully restored, so a failed restore can be undone.
func (u *Updater) restore(ctx context.Context, p plan) error {
	file, err := os.Open(p.backupPath) //nolint:gosec // path created by backup()
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if err := u.docker.CopyFile(ctx, p.db.ID, restoreDumpDir, restoreDumpName, file, info.Size()); err != nil {
		return err
	}
	failedName := fmt.Sprintf("%s_failed_%s", p.dbName, u.now().UTC().Format("20060102t150405"))
	if err := u.psql(ctx, p, fmt.Sprintf(
		`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = %s AND pid <> pg_backend_pid()`,
		quoteLiteral(p.dbName))); err != nil {
		return err
	}
	if err := u.psql(ctx, p, fmt.Sprintf(`ALTER DATABASE %s RENAME TO %s`, quoteIdent(p.dbName), quoteIdent(failedName))); err != nil {
		return err
	}
	undo := func(cause error) error {
		_ = u.psql(ctx, p, fmt.Sprintf(`DROP DATABASE IF EXISTS %s`, quoteIdent(p.dbName)))
		if err := u.psql(ctx, p, fmt.Sprintf(`ALTER DATABASE %s RENAME TO %s`, quoteIdent(failedName), quoteIdent(p.dbName))); err != nil {
			return fmt.Errorf("%w; renaming %s back also failed: %w", cause, failedName, err)
		}
		return cause
	}
	if err := u.psql(ctx, p, fmt.Sprintf(`CREATE DATABASE %s OWNER %s`, quoteIdent(p.dbName), quoteIdent(p.dbUser))); err != nil {
		return undo(err)
	}
	if err := u.execDB(ctx, p, "pg_restore", "-U", p.dbUser, "-d", p.dbName, "--exit-on-error", restoreDumpDir+"/"+restoreDumpName); err != nil {
		return undo(err)
	}
	u.status.step(fmt.Sprintf("Database restored; the copy the failed version used is kept as %s", failedName))
	_ = u.execDB(ctx, p, "rm", "-f", restoreDumpDir+"/"+restoreDumpName)
	return nil
}

func (u *Updater) psql(ctx context.Context, p plan, statement string) error {
	return u.execDB(ctx, p, "psql", "-U", p.dbUser, "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-qAtc", statement)
}

func (u *Updater) execDB(ctx context.Context, p plan, cmd ...string) error {
	code, stderr, err := u.docker.Exec(ctx, p.db.ID, "postgres", cmd, io.Discard)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s exited %d: %s", cmd[0], code, strings.TrimSpace(stderr))
	}
	return nil
}

// waitHealthy waits for the engine health check and then asks the binary in
// the container for its version, so an old image answering healthy never
// counts as a successful upgrade.
func (u *Updater) waitHealthy(ctx context.Context, id, version string) error {
	deadline := u.now().Add(u.cfg.HealthTimeout)
	for {
		container, err := u.docker.InspectContainer(ctx, id)
		if err != nil {
			return err
		}
		switch {
		case !container.State.Running:
			return fmt.Errorf("container stopped (status %s, exit code %d)", container.State.Status, container.State.ExitCode)
		case container.HealthStatus() == "healthy", container.HealthStatus() == "" && u.now().After(deadline.Add(-u.cfg.HealthTimeout/2)):
			return u.checkVersion(ctx, id, version)
		case u.now().After(deadline):
			return fmt.Errorf("not healthy after %s (health %q)", u.cfg.HealthTimeout, container.HealthStatus())
		}
		if err := u.sleep(ctx, healthPollPeriod); err != nil {
			return err
		}
	}
}

func (u *Updater) checkVersion(ctx context.Context, id, version string) error {
	var stdout bytes.Buffer
	code, stderr, err := u.docker.Exec(ctx, id, "", []string{"/usr/local/bin/vaultctl", "--version"}, &stdout)
	if err != nil {
		return fmt.Errorf("read version: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("vaultctl --version exited %d: %s", code, strings.TrimSpace(stderr))
	}
	fields := strings.Fields(stdout.String())
	for _, field := range fields {
		if strings.TrimPrefix(field, "v") == version {
			return nil
		}
	}
	return fmt.Errorf("server reports %q, expected %s", strings.TrimSpace(stdout.String()), version)
}

func imageRepo(ref string) string {
	if at := strings.Index(ref, "@"); at >= 0 {
		ref = ref[:at]
	}
	if colon := strings.LastIndex(ref, ":"); colon > strings.LastIndex(ref, "/") {
		ref = ref[:colon]
	}
	return ref
}

func envValue(env []string, key, fallback string) string {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, key+"="); ok && value != "" {
			return value
		}
	}
	return fallback
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func quoteLiteral(value string) string {
	return `'` + strings.ReplaceAll(value, `'`, `''`) + `'`
}

// pruneBackups relies on the timestamp leading each file name, so name
// order is age order; current is never removed.
func pruneBackups(dir string, keep int, current string) {
	entries, err := filepath.Glob(filepath.Join(dir, "pre-upgrade-*.dump"))
	if err != nil || len(entries) <= keep {
		return
	}
	sort.Strings(entries)
	for _, stale := range entries[:len(entries)-keep] {
		if stale != current {
			_ = os.Remove(stale)
		}
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
