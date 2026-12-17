package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// A LifeRaft run belongs to one of two processes: the web server (Run now) or the one cron starts for
// a schedule. The progress map in liferaft_sync.go is only visible to whichever owns the run, so each
// run also leaves small files in its job folder for the other side:
//
//	.running.lock   locked (flock) for the whole run. The kernel drops the lock if the process dies,
//	                so a crashed run can never look like it is still going.
//	.progress.json  the same snapshot kept in memory, rewritten about once a second.
//	.stop           created by the web server to ask a run it does not own to stop.
//
// Without this a scheduled backup showed as "Interrupted" while it was still working, with no
// progress and no way to stop it.
func jobRunLockPath(jobID string) string  { return filepath.Join(jobDataDir(jobID), ".running.lock") }
func jobProgressPath(jobID string) string { return filepath.Join(jobDataDir(jobID), ".progress.json") }
func jobStopPath(jobID string) string     { return filepath.Join(jobDataDir(jobID), ".stop") }

// holdLifeRaftRunLock marks jobID as running until release is called. It never prevents a backup: if
// the lock file can't be made (a full or failing disk), the run goes ahead and only its visibility to
// the other process is lost. Runs never contend for it -- the global queue lock sees to that.
func holdLifeRaftRunLock(jobID string) (release func()) {
	noop := func() {}
	if err := os.MkdirAll(jobDataDir(jobID), 0700); err != nil {
		return noop
	}
	f, err := os.OpenFile(jobRunLockPath(jobID), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return noop
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return noop
	}
	os.Remove(jobStopPath(jobID)) // left by a Stop that arrived as an earlier run was ending
	return func() {
		os.Remove(jobProgressPath(jobID))
		os.Remove(jobStopPath(jobID))
		f.Close() // closing releases the lock
	}
}

// lifeRaftRunLocked reports whether a process currently holds jobID's run lock. It asks in shared
// mode, so two status checks landing together never mistake each other for a run.
func lifeRaftRunLocked(jobID string) bool {
	f, err := os.Open(jobRunLockPath(jobID))
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == syscall.EWOULDBLOCK
}

var lifeRaftProgressWritten time.Time // guarded by liferaftRunningMu

// writeLifeRaftProgress mirrors p to disk, at most once a second unless force is set. Callers hold
// liferaftRunningMu. Best-effort: losing a progress update must never affect the backup itself.
func writeLifeRaftProgress(jobID string, p liferaftLiveProgress, force bool) {
	if !force && time.Since(lifeRaftProgressWritten) < time.Second {
		return
	}
	data, err := json.Marshal(p)
	if err != nil {
		return
	}
	tmp := jobProgressPath(jobID) + ".tmp"
	if os.WriteFile(tmp, data, 0600) == nil && os.Rename(tmp, jobProgressPath(jobID)) == nil {
		lifeRaftProgressWritten = time.Now()
	}
}

// lifeRaftProgressElsewhere returns the progress of a run owned by another process, or nil if no
// process is running this job.
func lifeRaftProgressElsewhere(jobID string) *liferaftLiveProgress {
	if !lifeRaftRunLocked(jobID) {
		return nil
	}
	p := &liferaftLiveProgress{}
	if data, err := os.ReadFile(jobProgressPath(jobID)); err == nil {
		_ = json.Unmarshal(data, p)
	}
	if p.StartedAt.IsZero() { // no snapshot yet: don't let the page count up from year one
		p.StartedAt = time.Now().UTC()
	}
	return p
}

// requestLifeRaftStopElsewhere asks a run owned by another process to stop at its next checkpoint.
// False if no process is running this job. jobID builds a path, so callers must validate it first.
func requestLifeRaftStopElsewhere(jobID string) bool {
	if !lifeRaftRunLocked(jobID) {
		return false
	}
	return os.WriteFile(jobStopPath(jobID), nil, 0600) == nil
}
