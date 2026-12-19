// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// Space is a Genie space (now called a Genie Agent in the docs; the API
// paths still say spaces).
type Space struct {
	ID          string `json:"space_id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	WarehouseID string `json:"warehouse_id"`
	Serialized  string `json:"serialized_space"`
}

var spaceID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Space reads a space. With setup, it asks for the serialized space, which
// needs CAN EDIT.
func (c *Client) Space(ctx context.Context, id string, setup bool) (*Space, error) {
	var q url.Values
	if setup {
		q = url.Values{"include_serialized_space": {"true"}}
	}
	var s Space
	if err := c.call(ctx, http.MethodGet, "/api/2.0/genie/spaces/"+id, q, nil, &s); err != nil {
		return nil, err
	}
	if s.ID == "" {
		s.ID = id
	}
	return &s, nil
}

// SpaceNotFound is returned when no space has the name.
type SpaceNotFound struct {
	Name  string
	Known []string
}

func (e *SpaceNotFound) Error() string {
	if len(e.Known) == 0 {
		return fmt.Sprintf("no Genie space called %q, and you can't see any spaces", e.Name)
	}
	return fmt.Sprintf("no Genie space called %q. You can see: %s", e.Name, strings.Join(e.Known, ", "))
}

// FindSpace finds a space by ID or title.
func (c *Client) FindSpace(ctx context.Context, ref string) (*Space, error) {
	if spaceID.MatchString(ref) {
		s, err := c.Space(ctx, ref, false)
		if err == nil || !NotFound(err) {
			return s, err
		}
	}
	var known []string
	token := ""
	for page := 0; page < 100; page++ {
		q := url.Values{"page_size": {"100"}}
		if token != "" {
			q.Set("page_token", token)
		}
		var r struct {
			Spaces        []Space `json:"spaces"`
			NextPageToken string  `json:"next_page_token"`
		}
		if err := c.call(ctx, http.MethodGet, "/api/2.0/genie/spaces", q, nil, &r); err != nil {
			return nil, err
		}
		for i := range r.Spaces {
			if strings.EqualFold(r.Spaces[i].Title, ref) || r.Spaces[i].ID == ref {
				return &r.Spaces[i], nil
			}
			known = append(known, r.Spaces[i].Title)
		}
		if r.NextPageToken == "" {
			break
		}
		token = r.NextPageToken
	}
	return nil, &SpaceNotFound{Name: ref, Known: known}
}

// Setup is the part of a serialized space that Countermark reads.
type Setup struct {
	DataSources struct {
		Tables      []struct{ Identifier string } `json:"tables"`
		MetricViews []struct{ Identifier string } `json:"metric_views"`
	} `json:"data_sources"`
	Instructions struct {
		ExampleSQLs []struct {
			Question   lines `json:"question"`
			SQL        lines `json:"sql"`
			Parameters []any `json:"parameters"`
		} `json:"example_question_sqls"`
	} `json:"instructions"`
	Benchmarks struct {
		Questions []struct {
			Question lines `json:"question"`
			Answer   []struct {
				Format  string `json:"format"`
				Content lines  `json:"content"`
			} `json:"answer"`
		} `json:"questions"`
	} `json:"benchmarks"`
}

// lines is text stored as one string or as an array of lines.
type lines string

func (l *lines) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*l = lines(s)
		return nil
	}
	var a []string
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*l = lines(strings.Join(a, ""))
	return nil
}

// ParseSetup reads a serialized space.
func ParseSetup(s string) (*Setup, error) {
	var st Setup
	if err := json.Unmarshal([]byte(s), &st); err != nil {
		return nil, fmt.Errorf("can't read the space's setup: %w", err)
	}
	return &st, nil
}

// Examples returns the space's example SQL and benchmark questions with a
// SQL answer. Examples with parameters are left out: they have no single
// answer. skipped counts them.
func (st *Setup) Examples() (out []model.ExampleQuery, skipped int) {
	n := 0
	add := func(q, sql string) {
		q, sql = strings.TrimSpace(q), strings.TrimSpace(sql)
		if q == "" || sql == "" {
			return
		}
		n++
		out = append(out, model.ExampleQuery{Number: n, Question: q, Dialect: "sql", Text: sql})
	}
	for _, e := range st.Instructions.ExampleSQLs {
		if len(e.Parameters) > 0 {
			skipped++
			continue
		}
		add(string(e.Question), string(e.SQL))
	}
	for _, b := range st.Benchmarks.Questions {
		for _, a := range b.Answer {
			if strings.EqualFold(a.Format, "SQL") {
				add(string(b.Question), string(a.Content))
				break
			}
		}
	}
	return out, skipped
}

// Message is a Genie message.
type Message struct {
	ID             string `json:"message_id"`
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
	Content        string `json:"content"`
	Attachments    []struct {
		AttachmentID string `json:"attachment_id"`
		Text         *struct {
			Content string `json:"content"`
			Purpose string `json:"purpose"`
		} `json:"text"`
		Query *struct {
			Title       string `json:"title"`
			Query       string `json:"query"`
			Description string `json:"description"`
			StatementID string `json:"statement_id"`
		} `json:"query"`
	} `json:"attachments"`
	Error *struct {
		Error string `json:"error"`
		Type  string `json:"type"`
	} `json:"error"`
}

// GenieError is a message that ended FAILED or CANCELLED.
type GenieError struct {
	Status, Type, Message string
}

func (e *GenieError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = "no reason given"
	}
	if e.Type != "" {
		return fmt.Sprintf("Genie couldn't answer (%s): %s", e.Type, msg)
	}
	return "Genie couldn't answer: " + msg
}

// RateLimited reports whether Genie said to slow down.
func (e *GenieError) RateLimited() bool { return strings.HasPrefix(e.Type, "RATE_LIMIT_EXCEEDED") }

// Answer is what Genie said to one question.
type Answer struct {
	ConversationID string
	Text           string
	Query          string
	Rows           *model.ResultTable
}

// AskOptions tune how long to wait.
type AskOptions struct {
	// Poll is the first wait between status checks; it grows to 5 seconds.
	Poll time.Duration
	// Timeout is the longest a question may take: 10 minutes unless set.
	Timeout time.Duration
	// Keep keeps the conversation instead of deleting it afterwards.
	Keep bool
}

// Ask starts a new conversation with one question and waits for the
// answer, polling every 1 to 5 seconds for up to 10 minutes, as the docs
// advise. The conversation is deleted afterwards, so runs don't fill the
// space's conversation limit.
func (c *Client) Ask(ctx context.Context, space, question string, o AskOptions) (*Answer, error) {
	if o.Poll == 0 {
		o.Poll = time.Second
	}
	if o.Timeout == 0 {
		o.Timeout = 10 * time.Minute
	}
	ctx, done := context.WithTimeout(ctx, o.Timeout)
	defer done()
	var start struct {
		ConversationID string   `json:"conversation_id"`
		MessageID      string   `json:"message_id"`
		Message        *Message `json:"message"`
	}
	base := "/api/2.0/genie/spaces/" + space
	if err := c.call(ctx, http.MethodPost, base+"/start-conversation", nil, map[string]any{"content": question}, &start); err != nil {
		return nil, err
	}
	m := start.Message
	if m == nil {
		m = &Message{}
	}
	conv, msg := firstOf(start.ConversationID, m.ConversationID), firstOf(start.MessageID, m.ID)
	if conv == "" || msg == "" {
		return nil, errors.New("the answer to start-conversation named no conversation")
	}
	if !o.Keep {
		defer c.deleteConversation(ctx, space, conv)
	}
	path := fmt.Sprintf("%s/conversations/%s/messages/%s", base, conv, msg)
	wait := o.Poll
	for !finished(m.Status) {
		if err := c.sleep(ctx, wait); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, fmt.Errorf("no answer from Genie in %s", o.Timeout)
			}
			return nil, err
		}
		wait = min(wait*2, 5*time.Second)
		m = &Message{}
		if err := c.call(ctx, http.MethodGet, path, nil, nil, m); err != nil {
			return nil, err
		}
	}
	if m.Status != "COMPLETED" {
		ge := &GenieError{Status: m.Status}
		if m.Error != nil {
			ge.Type, ge.Message = m.Error.Type, m.Error.Error
		}
		return nil, ge
	}
	a := &Answer{ConversationID: conv}
	var texts []string
	for _, at := range m.Attachments {
		switch {
		case at.Text != nil && at.Text.Purpose != "FOLLOW_UP_QUESTION":
			texts = append(texts, at.Text.Content)
		case at.Query != nil:
			a.Query = at.Query.Query
			if at.Query.Description != "" {
				texts = append(texts, at.Query.Description)
			}
			var qr struct {
				StatementResponse *StatementResponse `json:"statement_response"`
			}
			err := c.call(ctx, http.MethodGet, path+"/attachments/"+at.AttachmentID+"/query-result", nil, nil, &qr)
			if err == nil && qr.StatementResponse != nil {
				if t, err := c.Table(ctx, qr.StatementResponse); err == nil {
					a.Rows = t
				}
			}
		}
	}
	a.Text = strings.TrimSpace(strings.Join(texts, "\n\n"))
	return a, nil
}

func finished(status string) bool {
	switch status {
	case "COMPLETED", "FAILED", "CANCELLED", "QUERY_RESULT_EXPIRED":
		return true
	}
	return false
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// A conversation Countermark started and couldn't delete yet.
type undeleted struct {
	space, conv string
	err         error
}

// deleteConversation deletes a test conversation. A busy run is often
// throttled, so a delete gets time to wait for its turn; one that still
// fails is kept and tried again at the end of the run (RetryDeletes).
func (c *Client) deleteConversation(ctx context.Context, space, conv string) {
	wait := 2 * time.Minute
	if ctx.Err() != nil {
		wait = 15 * time.Second // stopped or timed out: don't hold the run up
	}
	if err := c.delete(space, conv, wait); err != nil {
		c.mu.Lock()
		c.undeleted = append(c.undeleted, undeleted{space, conv, err})
		c.mu.Unlock()
	}
}

func (c *Client) delete(space, conv string, wait time.Duration) error {
	ctx, done := context.WithTimeout(context.Background(), wait)
	defer done()
	return c.call(ctx, http.MethodDelete, "/api/2.0/genie/spaces/"+space+"/conversations/"+conv, nil, nil, nil)
}

// RetryDeletes tries once more to delete the test conversations that
// couldn't be deleted during the run.
func (c *Client) RetryDeletes() {
	c.mu.Lock()
	left := c.undeleted
	c.undeleted = nil
	c.mu.Unlock()
	var still []undeleted
	for _, u := range left {
		if err := c.delete(u.space, u.conv, time.Minute); err != nil {
			u.err = err
			still = append(still, u)
		}
	}
	c.mu.Lock()
	c.undeleted = append(c.undeleted, still...)
	c.mu.Unlock()
}

// Undeleted is the number of test conversations that couldn't be deleted,
// and why the last of them couldn't.
func (c *Client) Undeleted() (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.undeleted) == 0 {
		return 0, nil
	}
	return len(c.undeleted), c.undeleted[len(c.undeleted)-1].err
}
