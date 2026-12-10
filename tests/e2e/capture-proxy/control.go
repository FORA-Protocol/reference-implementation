package main

import (
	"encoding/json"
	"net/http"
	"strconv"
)

// controlHandler serves the harness's reads of the record and its faults, on a
// listener of its own so no path here can shadow a path of a party the proxy
// forwards to.
//
//   - GET /healthz answers 200 once the proxy runs;
//   - GET /captured answers the records past the sequence number "after",
//     narrowed to those whose request target, body, header values or decoded
//     message contain "contains". The answer also carries the oldest sequence
//     number still kept, so a reader can tell a window that is empty from one
//     whose records were evicted;
//   - GET /latest answers the latest sequence number taken, where a reader's
//     window begins;
//   - POST /faults arms the fault its JSON body names (faults.go), one that
//     drops or one that holds, and answers 201 with the fault's id; a body that
//     names no complete fault, or a hold with no request or time, gets 400;
//   - DELETE /faults/{id} disarms that fault and answers 204, or 404 when no
//     fault is armed under that id.
func controlHandler(book *store, armed *faults) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /captured", func(w http.ResponseWriter, r *http.Request) {
		params := r.URL.Query()
		var after int64
		if raw := params.Get("after"); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 0 {
				http.Error(w, "after must be a sequence number", http.StatusBadRequest)
				return
			}
			after = n
		}
		answer := book.read(query{after: after, contains: params.Get("contains")})
		writeJSON(w, http.StatusOK, answer)
	})
	mux.HandleFunc("GET /latest", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]int64{"latest": book.latest()})
	})
	mux.HandleFunc("POST /faults", func(w http.ResponseWriter, r *http.Request) {
		var f fault
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&f); err != nil {
			http.Error(w, "the body must be a fault: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := f.validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]int64{"id": armed.arm(f)})
	})
	mux.HandleFunc("DELETE /faults/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || !armed.disarm(id) {
			http.Error(w, "no fault is armed under that id", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
