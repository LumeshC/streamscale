package extraction

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
)

// fakeLifecycle records calls and serves canned batches.
type fakeLifecycle struct {
	calls       []string
	jobsCutoff  time.Time
	rawCutoff   time.Time
	legacy      []string
	garbage     [][]string // successive ClaimGarbage batches
	claimErr    error
	finished    []string
	versionKeep int
}

func (f *fakeLifecycle) ExpireJobs(_ context.Context, before time.Time, _ int) (int, error) {
	f.calls = append(f.calls, "jobs")
	f.jobsCutoff = before
	return 2, nil
}
func (f *fakeLifecycle) ExpireRaw(_ context.Context, before time.Time, _ int) ([]string, int, error) {
	f.calls = append(f.calls, "raw")
	f.rawCutoff = before
	return f.legacy, 3, nil
}
func (f *fakeLifecycle) PruneVersions(_ context.Context, keep, _ int) (int, error) {
	f.calls = append(f.calls, "versions")
	f.versionKeep = keep
	return 4, nil
}
func (f *fakeLifecycle) ClaimGarbage(context.Context, time.Duration, int) ([]string, int64, error) {
	f.calls = append(f.calls, "claim")
	if f.claimErr != nil {
		return nil, 0, f.claimErr
	}
	if len(f.garbage) == 0 {
		return nil, 0, nil
	}
	b := f.garbage[0]
	f.garbage = f.garbage[1:]
	return b, int64(10 * len(b)), nil
}
func (f *fakeLifecycle) FinishGarbage(_ context.Context, keys []string) error {
	f.calls = append(f.calls, "finish")
	f.finished = append(f.finished, keys...)
	return nil
}

func lifecycleService(objs fakeObjects, lc Lifecycle) *Service {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	return &Service{Objects: objs, Log: discardLog(), Now: func() time.Time { return now },
		Settings: Settings{Lifecycle: lc}}
}

func TestCleanupDefaultsKeepEverything(t *testing.T) {
	objs := fakeObjects{"extraction/v1/objects/o/aa": []byte("x")}
	f := &fakeLifecycle{garbage: [][]string{{"extraction/v1/objects/o/aa"}}}
	rep := lifecycleService(objs, Lifecycle{}).RunCleanup(context.Background(), f)
	// Decision D2: no retention by default. Only unreferenced objects are collected.
	if strings.Join(f.calls, ",") != "claim,finish" {
		t.Fatalf("calls %v", f.calls)
	}
	if rep.ObjectsDeleted != 1 || rep.BytesFreed != 10 || len(objs) != 0 || rep.Error != "" {
		t.Fatalf("report %+v objs %v", rep, objs)
	}
}

func TestCleanupAppliesRetention(t *testing.T) {
	objs := fakeObjects{"extraction/v1/j1/raw": []byte("x"), "extraction/v1/j2/raw": []byte("y")}
	f := &fakeLifecycle{legacy: []string{"extraction/v1/j1/raw"}}
	svc := lifecycleService(objs, Lifecycle{RawDays: 30, ResultsDays: 365, VersionsKeep: 5})
	rep := svc.RunCleanup(context.Background(), f)
	if strings.Join(f.calls, ",") != "jobs,raw,versions,claim" {
		t.Fatalf("calls %v", f.calls)
	}
	now := svc.now()
	if !f.jobsCutoff.Equal(now.AddDate(-1, 0, 0)) || !f.rawCutoff.Equal(now.AddDate(0, 0, -30)) || f.versionKeep != 5 {
		t.Fatalf("cutoffs %v %v keep %d", f.jobsCutoff, f.rawCutoff, f.versionKeep)
	}
	if rep.JobsExpired != 2 || rep.RawExpired != 3 || rep.VersionsPruned != 4 || rep.LegacyDeleted != 1 {
		t.Fatalf("report %+v", rep)
	}
	if _, ok := objs["extraction/v1/j1/raw"]; ok {
		t.Fatal("unreferenced legacy raw file kept")
	}
	if _, ok := objs["extraction/v1/j2/raw"]; !ok {
		t.Fatal("unrelated file deleted")
	}
	if svc.LastCleanup().At.IsZero() {
		t.Fatal("last cleanup not recorded")
	}
}

func TestCleanupFailureIsReportedAndFilesKept(t *testing.T) {
	objs := fakeObjects{"extraction/v1/objects/o/aa": []byte("x")}
	f := &fakeLifecycle{claimErr: errors.New("db down")}
	svc := lifecycleService(objs, Lifecycle{})
	rep := svc.RunCleanup(context.Background(), f)
	if !strings.Contains(rep.Error, "claim unreferenced objects: db down") || len(objs) != 1 {
		t.Fatalf("report %+v", rep)
	}
	if svc.LastCleanup().Error == "" {
		t.Fatal("failure not recorded")
	}
}

type failingDelete struct{ fakeObjects }

func (failingDelete) DeleteKeys(context.Context, []string) error { return errors.New("s3 down") }

func TestCleanupKeepsRowsWhenFileDeletionFails(t *testing.T) {
	f := &fakeLifecycle{garbage: [][]string{{"extraction/v1/objects/o/aa"}}}
	svc := lifecycleService(nil, Lifecycle{})
	svc.Objects = failingDelete{fakeObjects{}}
	rep := svc.RunCleanup(context.Background(), f)
	// The registry rows stay 'deleting' so the next run retries them.
	if len(f.finished) != 0 || !strings.Contains(rep.Error, "s3 down") {
		t.Fatalf("finished %v report %+v", f.finished, rep)
	}
}

func TestCleanupRunsAtMostEveryInterval(t *testing.T) {
	svc := lifecycleService(nil, Lifecycle{CleanupInterval: time.Hour})
	t0 := svc.now()
	if !svc.cleanupDue(t0) || svc.cleanupDue(t0.Add(59*time.Minute)) || !svc.cleanupDue(t0.Add(61*time.Minute)) {
		t.Fatal("cleanup cadence")
	}
}

type storageStore struct{ *fakeStore }

func (storageStore) Storage(context.Context) (*StorageReport, error) {
	return &StorageReport{Objects: 7, Bytes: 700, Unreferenced: 1}, nil
}

func TestStorageReportIsAdminOnly(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	// Service keys are not admins.
	if rec := e.do("GET", "/v1/admin/storage", "", nil); rec.Code != 403 {
		t.Fatalf("service key: %d", rec.Code)
	}
	e.hd.Service.Store = storageStore{e.store}
	for role, want := range map[string]int{"user": 403, "admin": 200} {
		req := httptest.NewRequest("GET", "/v1/admin/storage", nil)
		req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{ID: "user:u", UserID: "u", Role: role}))
		rec := httptest.NewRecorder()
		e.hd.storage(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: %d %s", role, rec.Code, rec.Body)
		}
		if want == 200 {
			m := decode(t, rec)
			if m["storage"].(map[string]any)["objects"] != float64(7) || m["last_cleanup"] != nil {
				t.Fatalf("report %v", m)
			}
		}
	}
}

func TestExpiredRawArtifact(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	jobID, sourceID := seedResult(t, e, 10)
	res := e.store.results[sourceID]
	at := time.Now()
	res.RawObjectKey, res.RawExpiredAt = nil, &at
	rec := e.do("GET", "/v1/extractions/"+jobID+"/sources/"+sourceID+"/artifacts/raw", "", nil)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "raw file expired (retention)") {
		t.Fatalf("expired raw: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/extractions/"+jobID+"/sources/"+sourceID+"/artifacts/text", "", nil); rec.Code != 200 {
		t.Fatalf("text after raw expiry: %d", rec.Code)
	}
	m := decode(t, e.do("GET", "/v1/extractions/"+jobID+"/sources/"+sourceID+"/result", "", nil))
	for _, a := range m["artifacts"].([]any) {
		if a.(map[string]any)["name"] == "raw" {
			t.Fatal("expired raw file still listed")
		}
	}
}

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
