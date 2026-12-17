package main

import (
	"encoding/json"
	"log"
	"net/http"
)

// lifeRaftJobView adds the "is this job running right now" flag and, when it is, a live progress
// snapshot -- both UI-visibility concerns only, so neither belongs on the persisted LifeRaftJob
// itself.
type lifeRaftJobView struct {
	LifeRaftJob
	Running  bool                  `json:"running"`
	Progress *liferaftLiveProgress `json:"progress,omitempty"`
}

func handleLifeRaftJobsList(w http.ResponseWriter, r *http.Request, _ string) {
	jobs, err := ListLifeRaftJobs()
	if err != nil {
		http.Error(w, `{"error":"`+jsonEscape(err.Error())+`"}`, http.StatusInternalServerError)
		return
	}
	views := make([]lifeRaftJobView, len(jobs))
	for i, j := range jobs {
		progress := LifeRaftLiveProgress(j.ID)
		if progress == nil {
			progress = lifeRaftProgressElsewhere(j.ID) // a scheduled run lives in cron's process, not this one
		}
		views[i] = lifeRaftJobView{LifeRaftJob: j, Running: progress != nil, Progress: progress}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(views)
}

func handleLifeRaftJobsSave(w http.ResponseWriter, r *http.Request, _ string) {
	var incoming LifeRaftJob
	if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
		http.Error(w, `{"error":"bad request"}`, http.StatusBadRequest)
		return
	}
	saved, err := SaveLifeRaftJob(incoming)
	if err != nil {
		http.Error(w, `{"error":"`+jsonEscape(err.Error())+`"}`, http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(saved)
}

func handleLifeRaftJobsDelete(w http.ResponseWriter, r *http.Request, _ string) {
	id := r.PathValue("id")
	if err := DeleteLifeRaftJob(id); err != nil {
		http.Error(w, `{"error":"`+jsonEscape(err.Error())+`"}`, http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

// handleLifeRaftJobRunNow kicks the run off in a goroutine and returns immediately -- a real
// SMB/FTP transfer can run for minutes, and holding the HTTP request open for that (plus this
// job's own place in the global run queue ahead of it, see acquireLifeRaftRunLock) isn't a
// reasonable request/response shape. The frontend is expected to poll GET .../runs afterward,
// same pattern the Docker tab's own run-container flow and the install flow already use for
// long-running actions.
func handleLifeRaftJobRunNow(w http.ResponseWriter, r *http.Request, _ string) {
	id := r.PathValue("id")
	jobs, err := ListLifeRaftJobs()
	if err != nil {
		http.Error(w, `{"error":"`+jsonEscape(err.Error())+`"}`, http.StatusInternalServerError)
		return
	}
	found := false
	for _, j := range jobs {
		if j.ID == id {
			found = true
			break
		}
	}
	if !found {
		http.Error(w, `{"error":"no such job"}`, http.StatusNotFound)
		return
	}
	go func() {
		if err := RunLifeRaftJobNow(id); err != nil {
			// Already recorded in this job's own run history by RunLifeRaftJob's own defer --
			// nothing more to do here than note it for the server's own log.
			log.Printf("liferaft: run-now for job %s finished with error: %v", id, err)
		}
	}()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"started": true})
}

func handleLifeRaftJobRuns(w http.ResponseWriter, r *http.Request, _ string) {
	id := r.PathValue("id")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ListLifeRaftRuns(id))
}

// handleLifeRaftJobStop signals a running job to stop at its next checkpoint (between files, not
// mid-transfer -- see RequestLifeRaftStop's own doc comment). Returns 409 if this job isn't the one
// currently running, since there's nothing to stop.
func handleLifeRaftJobStop(w http.ResponseWriter, r *http.Request, _ string) {
	id := r.PathValue("id")
	w.Header().Set("Content-Type", "application/json")
	// Try this process's own run first, then a scheduled one. The ID check matters for the second:
	// it writes a file into a folder named by the ID.
	if !RequestLifeRaftStop(id) && !(validLifeRaftJobID.MatchString(id) && requestLifeRaftStopElsewhere(id)) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"error": "this job isn't currently running"})
		return
	}
	json.NewEncoder(w).Encode(map[string]bool{"stopping": true})
}
