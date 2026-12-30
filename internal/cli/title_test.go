package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func runTitleCommand(t *testing.T, handler http.HandlerFunc, args ...string) (string, string, error) {
	t.Helper()
	auth, api := permissionTestAPI(t, handler)
	var out, errOut bytes.Buffer
	err := run(context.Background(), args, auth, api, strings.NewReader(""), &out, &errOut)
	return out.String(), errOut.String(), err
}

func decodeTitleSummary(t *testing.T, output string) regenerateTitlesSummary {
	t.Helper()
	var summary regenerateTitlesSummary
	if err := json.Unmarshal([]byte(output), &summary); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, output)
	}
	return summary
}

func sessionListPage(sessions string, extra string) string {
	page := `{"sessions":` + sessions
	if extra != "" {
		page += "," + extra
	}
	return page + "}"
}

func requestOffset(t *testing.T, r *http.Request) int {
	t.Helper()
	text := r.URL.Query().Get("offset")
	if text == "" {
		return 0
	}
	offset, err := strconv.Atoi(text)
	if err != nil {
		t.Fatalf("invalid offset query %q", text)
	}
	return offset
}

func TestRegenerateSessionTitle(t *testing.T) {
	auth, api := permissionTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/sessions/s-1/title/regenerate" ||
			r.Header.Get("Authorization") != "Bearer user-token" {
			t.Errorf("unexpected title request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"title":"Improved title"}`)
	})
	var out bytes.Buffer
	err := run(context.Background(), []string{"sessions", "regenerate-title", "s-1"},
		auth, api, strings.NewReader(""), &out, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]string
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result["title"] != "Improved title" {
		t.Fatalf("unexpected result: %q, %v", out.String(), err)
	}
}

func TestRegenerateSessionTitleErrorPropagation(t *testing.T) {
	for _, test := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusInternalServerError, `{"error":"title provider unavailable"}`, "HTTP 500: title provider unavailable"},
		{http.StatusUnauthorized, `{"message":"invalid token"}`, "authentication rejected"},
		{http.StatusBadGateway, `{"error_description":"upstream failed"}`, "HTTP 502: upstream failed"},
	} {
		t.Run(fmt.Sprint(test.status), func(t *testing.T) {
			attempts := 0
			output, _, err := runTitleCommand(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/sessions/s-1/title/regenerate" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer user-token" {
					t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
				}
				attempts++
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}, "sessions", "regenerate-title", "s-1")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want substring %q", err, test.want)
			}
			if output != "" {
				t.Fatalf("error response should not print a result, got %q", output)
			}
			if attempts != 1 {
				t.Fatalf("attempts = %d, want 1", attempts)
			}
		})
	}
}

func TestRegenerateTitlesDryRunDefaultOneCandidate(t *testing.T) {
	posts := 0
	var offsets []int
	output, _, err := runTitleCommand(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
			http.Error(w, "dry run must not POST", http.StatusInternalServerError)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/sessions" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer user-token" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
		}
		offsets = append(offsets, requestOffset(t, r))
		_, _ = io.WriteString(w, sessionListPage(`[
			{"id":"s-named","title":"Project sync","status":"active"},
			{"id":"s-missing","status":"ended"},
			{"id":"s-blank","title":"   ","status":"active"}
		]`, `"total":3,"offset":0,"limit":50`))
	}, "sessions", "regenerate-titles")
	if err != nil {
		t.Fatal(err)
	}
	if posts != 0 {
		t.Fatalf("dry run made %d POST requests", posts)
	}
	if len(offsets) != 1 || offsets[0] != 0 {
		t.Fatalf("offsets = %v", offsets)
	}
	summary := decodeTitleSummary(t, output)
	if summary.Mode != "dry-run" || summary.Limit != 1 || summary.CandidateCount != 1 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if len(summary.Candidates) != 1 || summary.Candidates[0].ID != "s-missing" || summary.Candidates[0].Title != "" {
		t.Fatalf("unexpected candidates: %+v", summary.Candidates)
	}
	if len(summary.Applied) != 0 || len(summary.Skipped) != 0 {
		t.Fatalf("dry run should not report applied or skipped: %+v", summary)
	}
}

func TestRegenerateTitlesEligibilityAndEndedSessions(t *testing.T) {
	output, _, err := runTitleCommand(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/sessions" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, sessionListPage(`[
			{"id":"s-named","title":"Project sync","status":"active"},
			{"id":"s-ended-named","title":"Named ended chat","status":"ended"},
			{"id":"s-missing","status":"active"},
			{"id":"s-blank","title":" \t\n ","status":"active"},
			{"id":"s-new","title":"  NEW cHaT  ","status":"ended"},
			{"id":"s-untitled","title":"uNtItLeD","status":"active"},
			{"id":"s-chinese","title":"  未命名  ","status":"ended"},
			{"id":"s-other","title":"Untitled draft","status":"active"}
		]`, `"has_more":false`))
	}, "sessions", "regenerate-titles", "--limit", "10")
	if err != nil {
		t.Fatal(err)
	}
	summary := decodeTitleSummary(t, output)
	if summary.Mode != "dry-run" || summary.Limit != 10 || summary.CandidateCount != 5 || len(summary.Candidates) != 5 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	want := []titleCandidate{
		{ID: "s-missing", Title: ""},
		{ID: "s-blank", Title: " \t\n "},
		{ID: "s-new", Title: "  NEW cHaT  "},
		{ID: "s-untitled", Title: "uNtItLeD"},
		{ID: "s-chinese", Title: "  未命名  "},
	}
	for i, candidate := range want {
		if summary.Candidates[i] != candidate {
			t.Fatalf("candidate %d = %+v, want %+v", i, summary.Candidates[i], candidate)
		}
	}
}

func TestRegenerateTitlesLimitValidation(t *testing.T) {
	requests := 0
	auth, api := permissionTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Error(w, "no request expected", http.StatusInternalServerError)
	})
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"sessions", "regenerate-titles", "--limit", "0"}, "between 1 and 10"},
		{[]string{"sessions", "regenerate-titles", "--limit", "-1"}, "between 1 and 10"},
		{[]string{"sessions", "regenerate-titles", "--limit", "11"}, "between 1 and 10"},
		{[]string{"sessions", "regenerate-titles", "--limit", "1.5"}, "invalid value"},
		{[]string{"sessions", "regenerate-titles", "extra"}, "usage: polyagent sessions regenerate-titles"},
	} {
		var out, errOut bytes.Buffer
		err := run(context.Background(), test.args, auth, api, strings.NewReader(""), &out, &errOut)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%v: error = %v, want substring %q", test.args, err, test.want)
		}
	}
	if requests != 0 {
		t.Fatalf("validation made %d API requests", requests)
	}
}

func TestRegenerateTitlesPaginationDuplicatesAndTermination(t *testing.T) {
	t.Run("deduplicates across offset pages", func(t *testing.T) {
		var offsets []int
		output, _, err := runTitleCommand(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/sessions" {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			offset := requestOffset(t, r)
			offsets = append(offsets, offset)
			switch offset {
			case 0:
				_, _ = io.WriteString(w, sessionListPage(`[
					{"id":"s-a","title":"Untitled","status":"active"},
					{"id":"s-b","title":"Named chat","status":"ended"}
				]`, `"has_more":true`))
			case 2:
				_, _ = io.WriteString(w, sessionListPage(`[
					{"id":"s-b","title":"Named chat","status":"ended"},
					{"id":"s-c","title":"","status":"ended"}
				]`, `"has_more":true`))
			case 4:
				_, _ = io.WriteString(w, sessionListPage(`[
					{"id":"s-d","title":"New chat","status":"active"}
				]`, `"has_more":false`))
			default:
				t.Errorf("unexpected offset %d", offset)
				http.Error(w, "page beyond provided fixture", http.StatusNotFound)
			}
		}, "sessions", "regenerate-titles", "--limit", "10")
		if err != nil {
			t.Fatal(err)
		}
		summary := decodeTitleSummary(t, output)
		wantIDs := []string{"s-a", "s-c", "s-d"}
		if summary.CandidateCount != len(wantIDs) || len(summary.Candidates) != len(wantIDs) {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		for i, id := range wantIDs {
			if summary.Candidates[i].ID != id {
				t.Fatalf("candidate %d = %+v, want ID %s", i, summary.Candidates[i], id)
			}
		}
		if fmt.Sprint(offsets) != "[0 2 4]" {
			t.Fatalf("offsets = %v", offsets)
		}
	})

	t.Run("empty page stops scan", func(t *testing.T) {
		var offsets []int
		output, _, err := runTitleCommand(t, func(w http.ResponseWriter, r *http.Request) {
			offset := requestOffset(t, r)
			offsets = append(offsets, offset)
			if offset == 0 {
				_, _ = io.WriteString(w, sessionListPage(`[{"id":"s-a","title":"New chat","status":"active"}]`, `"has_more":true`))
				return
			}
			_, _ = io.WriteString(w, sessionListPage(`[]`, ""))
		}, "sessions", "regenerate-titles", "--limit", "10")
		if err != nil {
			t.Fatal(err)
		}
		summary := decodeTitleSummary(t, output)
		if summary.CandidateCount != 1 || summary.Candidates[0].ID != "s-a" {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		if fmt.Sprint(offsets) != "[0 1]" {
			t.Fatalf("offsets = %v", offsets)
		}
	})

	t.Run("nonadvancing duplicate page stops scan", func(t *testing.T) {
		requests := 0
		output, _, err := runTitleCommand(t, func(w http.ResponseWriter, r *http.Request) {
			requests++
			if requests > 5 {
				t.Errorf("scan did not stop")
				http.Error(w, "too many requests", http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, sessionListPage(`[{"id":"s-a","title":"New chat","status":"active"}]`, `"has_more":true`))
		}, "sessions", "regenerate-titles", "--limit", "10")
		if err != nil {
			t.Fatal(err)
		}
		summary := decodeTitleSummary(t, output)
		if summary.CandidateCount != 1 || summary.Candidates[0].ID != "s-a" {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		if requests != 2 {
			t.Fatalf("requests = %d, want 2", requests)
		}
	})
}

func TestRegenerateTitlesMaximumLimit(t *testing.T) {
	var offsets []int
	output, _, err := runTitleCommand(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/sessions" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		offset := requestOffset(t, r)
		offsets = append(offsets, offset)
		if offset >= 12 {
			t.Errorf("scan read past the point where 10 candidates were collected: offset %d", offset)
			http.Error(w, "too far", http.StatusInternalServerError)
			return
		}
		var rows []string
		for i := offset; i < offset+3 && i < 12; i++ {
			rows = append(rows, fmt.Sprintf(`{"id":"s-%02d","title":"New chat","status":"active"}`, i))
		}
		_, _ = io.WriteString(w, sessionListPage("["+strings.Join(rows, ",")+"]", fmt.Sprintf(`"has_more":%t`, offset+3 < 12)))
	}, "sessions", "regenerate-titles", "--limit", "10")
	if err != nil {
		t.Fatal(err)
	}
	summary := decodeTitleSummary(t, output)
	if summary.Mode != "dry-run" || summary.Limit != 10 || summary.CandidateCount != 10 || len(summary.Candidates) != 10 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if summary.Candidates[0].ID != "s-00" || summary.Candidates[9].ID != "s-09" {
		t.Fatalf("candidates are not bounded in order: first=%s last=%s", summary.Candidates[0].ID, summary.Candidates[9].ID)
	}
	if fmt.Sprint(offsets) != "[0 3 6 9]" {
		t.Fatalf("offsets = %v", offsets)
	}
}

func TestRegenerateTitlesApplySkipsRenamedAndIsSequential(t *testing.T) {
	var mu sync.Mutex
	var events []string
	addEvent := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}
	output, _, err := runTitleCommand(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer user-token" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/sessions":
			addEvent("GET list offset=" + strconv.Itoa(requestOffset(t, r)))
			_, _ = io.WriteString(w, sessionListPage(`[
				{"id":"s-1","title":"New chat","status":"active"},
				{"id":"s-2","title":"Untitled","status":"active"},
				{"id":"s-named","title":"Named chat","status":"active"},
				{"id":"s-3","title":"","status":"ended"},
				{"id":"s-4","title":"未命名","status":"ended"}
			]`, `"has_more":false`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/sessions/s-1":
			addEvent("GET s-1")
			_, _ = io.WriteString(w, `{"session":{"id":"s-1","title":"New chat"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/sessions/s-2":
			addEvent("GET s-2")
			_, _ = io.WriteString(w, `{"session":{"id":"s-2","title":"Renamed by user"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/sessions/s-3":
			addEvent("GET s-3")
			_, _ = io.WriteString(w, `{"session":{"id":"s-3","title":"  "}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/sessions/s-1/title/regenerate":
			addEvent("POST s-1")
			_, _ = io.WriteString(w, `{"title":"First generated"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/sessions/s-3/title/regenerate":
			addEvent("POST s-3")
			_, _ = io.WriteString(w, `{"title":"Third generated"}`)
		default:
			addEvent(r.Method + " " + r.URL.Path)
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}, "sessions", "regenerate-titles", "--limit", "3", "--apply")
	if err != nil {
		t.Fatal(err)
	}
	summary := decodeTitleSummary(t, output)
	if summary.Mode != "apply" || summary.Limit != 3 || summary.CandidateCount != 3 || len(summary.Candidates) != 3 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if len(summary.Applied) != 2 || len(summary.Skipped) != 1 {
		t.Fatalf("unexpected applied/skipped: %+v", summary)
	}
	if summary.Applied[0].ID != "s-1" || summary.Applied[0].Title != "First generated" ||
		summary.Applied[0].PreviousTitle != "New chat" {
		t.Fatalf("first applied = %+v", summary.Applied[0])
	}
	if summary.Applied[1].ID != "s-3" || summary.Applied[1].Title != "Third generated" ||
		summary.Applied[1].PreviousTitle != "  " {
		t.Fatalf("second applied = %+v", summary.Applied[1])
	}
	if summary.Skipped[0].ID != "s-2" || summary.Skipped[0].Title != "Renamed by user" ||
		summary.Skipped[0].Reason == "" {
		t.Fatalf("skipped = %+v", summary.Skipped[0])
	}
	wantEvents := []string{
		"GET list offset=0",
		"GET s-1",
		"POST s-1",
		"GET s-2",
		"GET s-3",
		"POST s-3",
	}
	if fmt.Sprint(events) != fmt.Sprint(wantEvents) {
		t.Fatalf("events = %v, want %v", events, wantEvents)
	}
}

func TestRegenerateTitlesApplyStopsOnFailure(t *testing.T) {
	t.Run("provider failure on POST preserves earlier success", func(t *testing.T) {
		var mu sync.Mutex
		var events []string
		addEvent := func(event string) {
			mu.Lock()
			defer mu.Unlock()
			events = append(events, event)
		}
		output, _, err := runTitleCommand(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/sessions":
				addEvent("GET list")
				_, _ = io.WriteString(w, sessionListPage(`[
					{"id":"s-1","title":"New chat","status":"active"},
					{"id":"s-2","title":"Untitled","status":"active"},
					{"id":"s-3","title":"未命名","status":"ended"}
				]`, `"has_more":false`))
			case r.Method == http.MethodGet && r.URL.Path == "/api/sessions/s-1":
				addEvent("GET s-1")
				_, _ = io.WriteString(w, `{"session":{"id":"s-1","title":"New chat"}}`)
			case r.Method == http.MethodGet && r.URL.Path == "/api/sessions/s-2":
				addEvent("GET s-2")
				_, _ = io.WriteString(w, `{"session":{"id":"s-2","title":"Untitled"}}`)
			case r.Method == http.MethodPost && r.URL.Path == "/api/sessions/s-1/title/regenerate":
				addEvent("POST s-1")
				_, _ = io.WriteString(w, `{"title":"Good title"}`)
			case r.Method == http.MethodPost && r.URL.Path == "/api/sessions/s-2/title/regenerate":
				addEvent("POST s-2")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"error":"title provider unavailable"}`)
			default:
				addEvent(r.Method + " " + r.URL.Path)
				t.Errorf("unexpected request after failure: %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}, "sessions", "regenerate-titles", "--limit", "3", "--apply")
		if err == nil {
			t.Fatal("expected apply failure")
		}
		if !strings.Contains(err.Error(), "s-2") || !strings.Contains(err.Error(), "HTTP 502: title provider unavailable") {
			t.Fatalf("error = %v", err)
		}
		summary := decodeTitleSummary(t, output)
		if summary.Mode != "apply" || len(summary.Applied) != 1 || summary.Applied[0].ID != "s-1" ||
			summary.Applied[0].Title != "Good title" {
			t.Fatalf("earlier success was not preserved: %+v", summary)
		}
		wantEvents := []string{"GET list", "GET s-1", "POST s-1", "GET s-2", "POST s-2"}
		if fmt.Sprint(events) != fmt.Sprint(wantEvents) {
			t.Fatalf("events = %v, want %v", events, wantEvents)
		}
	})

	t.Run("API failure on re-read preserves earlier success", func(t *testing.T) {
		requests := map[string]int{}
		output, _, err := runTitleCommand(t, func(w http.ResponseWriter, r *http.Request) {
			requests[r.Method+" "+r.URL.Path]++
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/sessions":
				_, _ = io.WriteString(w, sessionListPage(`[
					{"id":"s-1","title":"New chat","status":"active"},
					{"id":"s-2","title":"Untitled","status":"active"},
					{"id":"s-3","title":"未命名","status":"ended"}
				]`, `"has_more":false`))
			case r.Method == http.MethodGet && r.URL.Path == "/api/sessions/s-1":
				_, _ = io.WriteString(w, `{"session":{"id":"s-1","title":"New chat"}}`)
			case r.Method == http.MethodGet && r.URL.Path == "/api/sessions/s-2":
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":"session store unavailable"}`)
			case r.Method == http.MethodPost && r.URL.Path == "/api/sessions/s-1/title/regenerate":
				_, _ = io.WriteString(w, `{"title":"Good title"}`)
			default:
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}, "sessions", "regenerate-titles", "--limit", "3", "--apply")
		if err == nil {
			t.Fatal("expected re-read failure")
		}
		if !strings.Contains(err.Error(), "s-2") || !strings.Contains(err.Error(), "HTTP 500: session store unavailable") {
			t.Fatalf("error = %v", err)
		}
		summary := decodeTitleSummary(t, output)
		if len(summary.Applied) != 1 || summary.Applied[0].ID != "s-1" {
			t.Fatalf("earlier success was not preserved: %+v", summary)
		}
		if requests["GET /api/sessions/s-3"] != 0 || requests["POST /api/sessions/s-3/title/regenerate"] != 0 ||
			requests["POST /api/sessions/s-2/title/regenerate"] != 0 {
			t.Fatalf("unexpected requests after failure: %v", requests)
		}
	})
}
