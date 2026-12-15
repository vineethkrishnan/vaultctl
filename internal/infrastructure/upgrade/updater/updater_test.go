// SPDX-License-Identifier: AGPL-3.0-or-later

package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vineethkrishnan/vaultctl/internal/infrastructure/dockerapi"
)

type fakeContainer struct {
	id      string
	name    string
	image   string
	running bool
	health  string
	version string
}

type fakeDocker struct {
	containers     map[string]*fakeContainer
	images         map[string]string
	nextID         int
	calls          []string
	execFail       map[string]int
	newHealth      string
	newVersion     string
	newExits       bool
	pullErr        error
	copiedBytes    int64
	labelOverrides map[string]string
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{
		containers: map[string]*fakeContainer{
			"app-1": {id: "app-1", name: "vaultctl-api", image: "ghcr.io/o/vaultctl:latest", running: true, health: "healthy", version: "1.0.0"},
			"db-1":  {id: "db-1", name: "vaultctl-db", image: "postgres:16-alpine", running: true},
		},
		images: map[string]string{
			"ghcr.io/o/vaultctl:latest": "1.0.0",
			"ghcr.io/o/vaultctl:1.1.0":  "1.1.0",
		},
		execFail:  map[string]int{},
		newHealth: "healthy",
	}
}

func (f *fakeDocker) find(ref string) (*fakeContainer, bool) {
	if container, ok := f.containers[ref]; ok {
		return container, true
	}
	for _, container := range f.containers {
		if container.name == ref {
			return container, true
		}
	}
	return nil, false
}

func (f *fakeDocker) InspectContainer(_ context.Context, name string) (dockerapi.Container, error) {
	container, ok := f.find(name)
	if !ok {
		return dockerapi.Container{}, dockerapi.ErrNotFound
	}
	imageJSON, _ := json.Marshal(container.image)
	envJSON, _ := json.Marshal([]string{"POSTGRES_USER=vaultctl", "POSTGRES_DB=vaultctl"})
	inspected := dockerapi.Container{
		ID: container.id, Name: container.name, Image: "id-" + f.images[container.image],
		Config: map[string]json.RawMessage{"Image": imageJSON, "Env": envJSON},
	}
	inspected.State.Running = container.running
	inspected.State.Status = map[bool]string{true: "running", false: "exited"}[container.running]
	if container.health != "" {
		inspected.State.Health = &struct {
			Status string `json:"Status"`
		}{Status: container.health}
	}
	return inspected, nil
}

func (f *fakeDocker) resolveImage(ref string) (string, bool) {
	if version, ok := strings.CutPrefix(ref, "id-"); ok {
		return version, true
	}
	version, ok := f.images[ref]
	return version, ok
}

func (f *fakeDocker) InspectImage(_ context.Context, ref string) (dockerapi.Image, error) {
	version, ok := f.resolveImage(ref)
	if !ok {
		return dockerapi.Image{}, dockerapi.ErrNotFound
	}
	image := dockerapi.Image{ID: "id-" + version}
	image.Config.Labels = map[string]string{versionLabel: version}
	return image, nil
}

func (f *fakeDocker) PullImage(_ context.Context, repo, tag string) error {
	f.calls = append(f.calls, "pull "+repo+":"+tag)
	return f.pullErr
}

func (f *fakeDocker) TagImage(_ context.Context, source, repo, tag string) error {
	f.calls = append(f.calls, "tag "+source+" "+repo+":"+tag)
	version, ok := f.resolveImage(source)
	if !ok {
		return dockerapi.ErrNotFound
	}
	f.images[repo+":"+tag] = version
	return nil
}

func (f *fakeDocker) StopContainer(_ context.Context, id string, _ time.Duration) error {
	f.calls = append(f.calls, "stop "+id)
	f.containers[id].running = false
	return nil
}

func (f *fakeDocker) StartContainer(_ context.Context, id string) error {
	f.calls = append(f.calls, "start "+id)
	container := f.containers[id]
	container.running = container.id == "app-1" || !f.newExits
	return nil
}

func (f *fakeDocker) RenameContainer(_ context.Context, id, name string) error {
	f.calls = append(f.calls, "rename "+id+" "+name)
	f.containers[id].name = name
	return nil
}

func (f *fakeDocker) RemoveContainer(_ context.Context, id string) error {
	f.calls = append(f.calls, "remove "+id)
	delete(f.containers, id)
	return nil
}

func (f *fakeDocker) CreateLike(_ context.Context, _ dockerapi.Container, name, image string, _ dockerapi.Image, labelOverrides map[string]string) (string, error) {
	f.labelOverrides = labelOverrides
	f.nextID++
	id := fmt.Sprintf("new-%d", f.nextID)
	f.calls = append(f.calls, "create "+name+" "+image)
	version := f.images[image]
	if f.newVersion != "" {
		version = f.newVersion
	}
	f.containers[id] = &fakeContainer{id: id, name: name, image: image, health: f.newHealth, version: version}
	return id, nil
}

func (f *fakeDocker) Exec(_ context.Context, id, _ string, cmd []string, stdout io.Writer) (int, string, error) {
	f.calls = append(f.calls, "exec "+id+" "+strings.Join(cmd, " "))
	if code := f.execFail[cmd[0]]; code != 0 {
		return code, cmd[0] + " broke", nil
	}
	switch cmd[0] {
	case "pg_dump":
		_, _ = io.WriteString(stdout, "PGDMP-fake")
	case "/usr/local/bin/vaultctl":
		_, _ = fmt.Fprintf(stdout, "vaultctl version %s (abc)\n", f.containers[id].version)
	}
	return 0, "", nil
}

func (f *fakeDocker) CopyFile(_ context.Context, id, dir, name string, content io.Reader, size int64) error {
	f.calls = append(f.calls, "copy "+id+" "+dir+"/"+name)
	n, _ := io.Copy(io.Discard, content)
	if n != size {
		return errors.New("short copy")
	}
	f.copiedBytes = n
	return nil
}

func (f *fakeDocker) LogTail(_ context.Context, _ string, _ int) (string, error) {
	return "panic: boom", nil
}

func newTestUpdater(t *testing.T, docker *fakeDocker) *Updater {
	t.Helper()
	updater, err := New(docker, Config{AppContainer: "vaultctl-api", DBContainer: "vaultctl-db", DataDir: t.TempDir(), HealthTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	updater.sleep = func(context.Context, time.Duration) error { return nil }
	return updater
}

func runToEnd(t *testing.T, updater *Updater, target string) Status {
	t.Helper()
	if err := updater.status.begin(target); err != nil {
		t.Fatal(err)
	}
	updater.run(context.Background(), target)
	return updater.Status()
}

func hasCall(docker *fakeDocker, prefix string) bool {
	return slices.ContainsFunc(docker.calls, func(call string) bool { return strings.HasPrefix(call, prefix) })
}

func TestUpgradeSucceeds(t *testing.T) {
	docker := newFakeDocker()
	updater := newTestUpdater(t, docker)
	status := runToEnd(t, updater, "1.1.0")

	if status.State != StateSucceeded || status.FromVersion != "1.0.0" || status.ToVersion != "1.1.0" {
		t.Fatalf("status = %+v", status)
	}
	if !hasCall(docker, "pull ghcr.io/o/vaultctl:1.1.0") || !hasCall(docker, "create vaultctl-api ghcr.io/o/vaultctl:latest") || !hasCall(docker, "remove app-1") {
		t.Errorf("calls = %v", docker.calls)
	}
	if hasCall(docker, "copy ") {
		t.Error("database restored on a successful upgrade")
	}
	if docker.labelOverrides[composeImageLabel] != "id-1.1.0" {
		t.Errorf("compose image label not pointed at the new image: %v", docker.labelOverrides)
	}
	backups, _ := filepath.Glob(filepath.Join(updater.cfg.DataDir, "backups", "*.dump"))
	if len(backups) != 1 {
		t.Errorf("backups = %v", backups)
	}
}

func TestUpgradeRollsBackWhenNewVersionCrashes(t *testing.T) {
	docker := newFakeDocker()
	docker.newExits = true
	updater := newTestUpdater(t, docker)
	status := runToEnd(t, updater, "1.1.0")

	if status.State != StateRolledBack || !strings.Contains(status.Error, "container stopped") {
		t.Fatalf("status = %+v", status)
	}
	if status.FailureLog != "panic: boom" {
		t.Errorf("failure log = %q", status.FailureLog)
	}
	for _, want := range []string{"remove new-1", "copy db-1 /tmp/vaultctl-restore.dump", "exec db-1 pg_restore", "rename app-1 vaultctl-api", "start app-1"} {
		if !hasCall(docker, want) {
			t.Errorf("missing call %q in %v", want, docker.calls)
		}
	}
	if docker.images["ghcr.io/o/vaultctl:latest"] != "1.0.0" {
		t.Errorf("latest still points at the failed release: %v", docker.images)
	}
	if docker.copiedBytes != int64(len("PGDMP-fake")) {
		t.Errorf("restored %d bytes", docker.copiedBytes)
	}
	if app := docker.containers["app-1"]; app.name != "vaultctl-api" || !app.running {
		t.Errorf("previous container not restored: %+v", app)
	}
}

func TestUpgradeRollsBackWhenNewContainerRunsWrongVersion(t *testing.T) {
	docker := newFakeDocker()
	docker.newVersion = "1.0.0"
	status := runToEnd(t, newTestUpdater(t, docker), "1.1.0")
	if status.State != StateRolledBack || !strings.Contains(status.Error, "expected 1.1.0") {
		t.Fatalf("status = %+v", status)
	}
}

func TestBackupFailureRestartsTheOldServerAndAborts(t *testing.T) {
	docker := newFakeDocker()
	docker.execFail["pg_dump"] = 1
	status := runToEnd(t, newTestUpdater(t, docker), "1.1.0")
	if status.State != StateAborted || !strings.Contains(status.Error, "database backup") {
		t.Fatalf("status = %+v", status)
	}
	if hasCall(docker, "create ") || hasCall(docker, "copy ") {
		t.Errorf("server replaced or database restored: %v", docker.calls)
	}
	if app := docker.containers["app-1"]; app.name != "vaultctl-api" || !app.running {
		t.Errorf("old server not running again: %+v", app)
	}
}

func TestBackupIsTakenAfterTheServerStops(t *testing.T) {
	docker := newFakeDocker()
	runToEnd(t, newTestUpdater(t, docker), "1.1.0")
	stop := slices.IndexFunc(docker.calls, func(call string) bool { return call == "stop app-1" })
	dump := slices.IndexFunc(docker.calls, func(call string) bool { return strings.HasPrefix(call, "exec db-1 pg_dump") })
	if stop < 0 || dump < 0 || stop > dump {
		t.Errorf("dump must follow the stop: %v", docker.calls)
	}
}

func TestPruneKeepsNewestBackupsRegardlessOfVersionNames(t *testing.T) {
	dir := t.TempDir()
	names := []string{
		"pre-upgrade-20260101T000000Z-1.9.0-to-1.9.1.dump",
		"pre-upgrade-20260201T000000Z-1.9.1-to-1.9.2.dump",
		"pre-upgrade-20260301T000000Z-1.10.0-to-1.10.1.dump",
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	current := filepath.Join(dir, names[2])
	pruneBackups(dir, 1, current)
	if _, err := os.Stat(current); err != nil {
		t.Errorf("newest backup removed: %v", err)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*.dump"))
	if len(left) != 1 {
		t.Errorf("left = %v", left)
	}
}

func TestUpgradeRefusesAPinnedImage(t *testing.T) {
	docker := newFakeDocker()
	docker.containers["app-1"].image = "ghcr.io/o/vaultctl:1.0.0"
	docker.images["ghcr.io/o/vaultctl:1.0.0"] = "1.0.0"
	status := runToEnd(t, newTestUpdater(t, docker), "1.1.0")
	if status.State != StateAborted || !strings.Contains(status.Error, "VAULTCTL_VERSION=latest") || hasCall(docker, "pull ") {
		t.Fatalf("status = %+v calls = %v", status, docker.calls)
	}
}

func TestUpgradeAbortsWhenPullFails(t *testing.T) {
	docker := newFakeDocker()
	docker.pullErr = errors.New("manifest unknown")
	status := runToEnd(t, newTestUpdater(t, docker), "1.1.0")
	if status.State != StateAborted || hasCall(docker, "stop ") {
		t.Fatalf("status = %+v calls = %v", status, docker.calls)
	}
}

func TestUpgradeAbortsOnLeftoverPreviousContainer(t *testing.T) {
	docker := newFakeDocker()
	docker.containers["old"] = &fakeContainer{id: "old", name: "vaultctl-api-previous"}
	status := runToEnd(t, newTestUpdater(t, docker), "1.1.0")
	if status.State != StateAborted || !strings.Contains(status.Error, "left over") {
		t.Fatalf("status = %+v", status)
	}
}

func TestFailedRestoreRenamesTheDatabaseBackAndReportsFailed(t *testing.T) {
	docker := newFakeDocker()
	docker.newExits = true
	docker.execFail["pg_restore"] = 1
	status := runToEnd(t, newTestUpdater(t, docker), "1.1.0")
	if status.State != StateFailed || !strings.Contains(status.Error, "rollback failed") {
		t.Fatalf("status = %+v", status)
	}
	renames := 0
	for _, call := range docker.calls {
		if strings.Contains(call, "ALTER DATABASE") {
			renames++
		}
	}
	if renames != 2 {
		t.Errorf("expected the database renamed away and back, calls = %v", docker.calls)
	}
}

func TestStartRejectsBadTargetsAndConcurrentRuns(t *testing.T) {
	updater := newTestUpdater(t, newFakeDocker())
	for _, target := range []string{"", "latest", "1.2", "1.2.3; rm -rf /", "../1.2.3"} {
		if err := updater.Start(target); !errors.Is(err, ErrInvalidTarget) {
			t.Errorf("Start(%q) = %v", target, err)
		}
	}
	if err := updater.status.begin("1.1.0"); err != nil {
		t.Fatal(err)
	}
	if err := updater.Start("1.1.0"); !errors.Is(err, ErrBusy) {
		t.Errorf("second Start = %v", err)
	}
}

func TestInterruptedRunIsReportedAsFailedAfterRestart(t *testing.T) {
	dir := t.TempDir()
	raw, _ := json.Marshal(Status{State: StateRunning, ToVersion: "1.1.0"})
	if err := os.WriteFile(filepath.Join(dir, "status.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	updater, err := New(newFakeDocker(), Config{AppContainer: "a", DBContainer: "d", DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if status := updater.Status(); status.State != StateFailed || status.Error == "" {
		t.Errorf("status = %+v", status)
	}
}

func TestImageRepo(t *testing.T) {
	for ref, want := range map[string]string{
		"ghcr.io/o/vaultctl:latest":      "ghcr.io/o/vaultctl",
		"localhost:5000/vaultctl:1.2.3":  "localhost:5000/vaultctl",
		"localhost:5000/vaultctl":        "localhost:5000/vaultctl",
		"ghcr.io/o/vaultctl@sha256:abcd": "ghcr.io/o/vaultctl",
		"vaultctl:1.0.0":                 "vaultctl",
	} {
		if got := imageRepo(ref); got != want {
			t.Errorf("imageRepo(%q) = %q, want %q", ref, got, want)
		}
	}
}
