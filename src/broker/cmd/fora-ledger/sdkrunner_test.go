// SDKRunner against a CloudWatch Logs stand-in: an HTTP server that answers the
// FilterLogEvents wire protocol. CloudWatch is the external API, so it is
// replaced at its HTTP boundary and the real SDK client runs in between.
package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func fakeCloudWatch(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	t.Setenv("AWS_ENDPOINT_URL_CLOUDWATCH_LOGS", ts.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_CONFIG_FILE", "/dev/null")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

type filterRequest struct {
	LogGroupName  string `json:"logGroupName"`
	FilterPattern string `json:"filterPattern"`
	StartTime     int64  `json:"startTime"`
	EndTime       int64  `json:"endTime"`
	NextToken     string `json:"nextToken"`
}

// The runner sends the group, the digest as the pattern and the time window, and
// reads every page: CloudWatch can return a match on a later page after empty
// ones.
func TestSDKRunner_readsEveryPage(t *testing.T) {
	since, until := time.UnixMilli(1786000000000), time.UnixMilli(1786000600000)
	var asked []filterRequest
	fakeCloudWatch(t, func(w http.ResponseWriter, r *http.Request) {
		var req filterRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		asked = append(asked, req)
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		if req.NextToken == "" {
			_, _ = w.Write([]byte(`{"events":[],"nextToken":"page-2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"events":[{"message":"line one"},{"message":"line two"}]}`))
	})

	got, err := (&SDKRunner{}).FilterLogEvents(
		t.Context(),
		"us-east-1",
		"/aws/lambda/us-east-1.edge",
		digestA,
		since,
		until,
	)
	if err != nil {
		t.Fatalf("filter: %v", err)
	}
	if !slices.Equal(got, []string{"line one", "line two"}) {
		t.Errorf("messages = %q", got)
	}
	if len(asked) != 2 {
		t.Fatalf("asked %d pages, want 2", len(asked))
	}
	first := asked[0]
	if first.LogGroupName != "/aws/lambda/us-east-1.edge" || first.FilterPattern != digestA ||
		first.StartTime != since.UnixMilli() || first.EndTime != until.UnixMilli() {
		t.Errorf("request = %+v", first)
	}
}

// A region where the function never ran has no log group. CloudWatch answers
// ResourceNotFoundException, and the sweep must see errNoSuchLogGroup, not a
// failure that stops it.
func TestSDKRunner_missingLogGroupIsErrNoSuchLogGroup(t *testing.T) {
	fakeCloudWatch(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"__type":"ResourceNotFoundException","message":"The specified log group does not exist."}`))
	})

	_, err := (&SDKRunner{}).FilterLogEvents(
		t.Context(),
		"eu-west-1",
		"/aws/lambda/us-east-1.edge",
		digestA,
		time.Unix(0, 0),
		time.Time{},
	)
	if !errors.Is(err, errNoSuchLogGroup) {
		t.Errorf("err = %v, want errNoSuchLogGroup", err)
	}
}
