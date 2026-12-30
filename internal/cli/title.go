package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Duke-ECE/managed-agents-cli/internal/platform"
)

const (
	sessionTitleScanPageSize = 50
	minRegenerateTitlesLimit = 1
	maxRegenerateTitlesLimit = 10
)

type titleCandidate struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type appliedTitle struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	PreviousTitle string `json:"previous_title"`
}

type skippedTitle struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Reason string `json:"reason"`
}

type regenerateTitlesSummary struct {
	Mode           string           `json:"mode"`
	Limit          int              `json:"limit"`
	CandidateCount int              `json:"candidate_count"`
	Candidates     []titleCandidate `json:"candidates"`
	Applied        []appliedTitle   `json:"applied"`
	Skipped        []skippedTitle   `json:"skipped"`
}

func isEligibleTitle(title string) bool {
	switch strings.ToLower(strings.TrimSpace(title)) {
	case "", "new chat", "untitled", "未命名":
		return true
	}
	return false
}

func listEligibleTitleCandidates(ctx context.Context, api platform.API, limit int) ([]titleCandidate, error) {
	candidates := make([]titleCandidate, 0, limit)
	seen := make(map[string]bool)
	offset := 0
	for {
		query := url.Values{
			"limit":  {strconv.Itoa(sessionTitleScanPageSize)},
			"offset": {strconv.Itoa(offset)},
		}
		data, err := api.JSON(ctx, http.MethodGet, "/api/sessions?"+query.Encode(), nil)
		if err != nil {
			return nil, fmt.Errorf("listing sessions: %w", err)
		}
		var page struct {
			Sessions []titleCandidate `json:"sessions"`
			HasMore  bool             `json:"has_more"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, fmt.Errorf("invalid session list: %w", err)
		}
		newSessions := 0
		for _, session := range page.Sessions {
			if session.ID == "" || seen[session.ID] {
				continue
			}
			seen[session.ID] = true
			newSessions++
			if isEligibleTitle(session.Title) {
				candidates = append(candidates, session)
				if len(candidates) == limit {
					return candidates, nil
				}
			}
		}
		if !page.HasMore || newSessions == 0 {
			return candidates, nil
		}
		offset += len(page.Sessions)
	}
}

func parseWrappedSessionTitle(data json.RawMessage, sessionID string) (string, error) {
	var wrapper struct {
		Session *struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"session"`
	}
	if err := json.Unmarshal(data, &wrapper); err != nil {
		return "", fmt.Errorf("invalid session response for %s: %w", sessionID, err)
	}
	if wrapper.Session == nil || wrapper.Session.ID != sessionID {
		return "", fmt.Errorf("session response does not match %s", sessionID)
	}
	return wrapper.Session.Title, nil
}

func printTitleSummary(out io.Writer, summary regenerateTitlesSummary) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(summary)
}

func regenerateTitles(ctx context.Context, args []string, api platform.API, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("sessions regenerate-titles", flag.ContinueOnError)
	flags.SetOutput(errOut)
	limit := flags.Int("limit", 1, "maximum number of sessions to select (1-10)")
	apply := flags.Bool("apply", false, "regenerate titles; without this flag, only list candidates")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: polyagent sessions regenerate-titles [--limit N] [--apply]")
	}
	if *limit < minRegenerateTitlesLimit || *limit > maxRegenerateTitlesLimit {
		return errors.New("limit must be between 1 and 10")
	}
	candidates, err := listEligibleTitleCandidates(ctx, api, *limit)
	if err != nil {
		return err
	}
	summary := regenerateTitlesSummary{
		Mode:           "dry-run",
		Limit:          *limit,
		CandidateCount: len(candidates),
		Candidates:     candidates,
		Applied:        []appliedTitle{},
		Skipped:        []skippedTitle{},
	}
	if !*apply {
		return printTitleSummary(out, summary)
	}
	summary.Mode = "apply"
	var applyErr error
	for _, candidate := range candidates {
		raw, err := api.JSON(ctx, http.MethodGet, "/api/sessions/"+url.PathEscape(candidate.ID), nil)
		if err != nil {
			applyErr = fmt.Errorf("reading session %s before regenerating its title: %w", candidate.ID, err)
			break
		}
		currentTitle, err := parseWrappedSessionTitle(raw, candidate.ID)
		if err != nil {
			applyErr = err
			break
		}
		if !isEligibleTitle(currentTitle) {
			summary.Skipped = append(summary.Skipped, skippedTitle{
				ID:     candidate.ID,
				Title:  currentTitle,
				Reason: "title is no longer eligible",
			})
			continue
		}
		raw, err = api.JSON(ctx, http.MethodPost, "/api/sessions/"+url.PathEscape(candidate.ID)+"/title/regenerate", nil)
		if err != nil {
			applyErr = fmt.Errorf("regenerating title for session %s: %w", candidate.ID, err)
			break
		}
		var result struct {
			Title string `json:"title"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			applyErr = fmt.Errorf("invalid title response for session %s: %w", candidate.ID, err)
			break
		}
		if strings.TrimSpace(result.Title) == "" {
			applyErr = fmt.Errorf("title response for session %s is empty; inspect the session before retrying", candidate.ID)
			break
		}
		summary.Applied = append(summary.Applied, appliedTitle{
			ID:            candidate.ID,
			Title:         result.Title,
			PreviousTitle: currentTitle,
		})
	}
	return errors.Join(applyErr, printTitleSummary(out, summary))
}
