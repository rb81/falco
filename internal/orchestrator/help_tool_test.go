// Tests the read_help tool: happy-path line paging through a bundled help
// file, the help/ prefix rule, missing ids, over-limit arguments and the
// missing skills store.
package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"falco/internal/content"
	"falco/internal/help"
	"falco/internal/inbox"
	"falco/internal/skills"
)

// helpToolFixture builds a loop whose skills store holds the bundled help files.
func helpToolFixture(t *testing.T) *Loop {
	t.Helper()
	loop, db, _ := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	store := skills.New(db)
	if err := help.Seed(context.Background(), store, content.New(db)); err != nil {
		t.Fatal(err)
	}
	loop.skills = store
	return loop
}

// readHelp runs read_help and decodes its page.
func readHelp(t *testing.T, loop *Loop, args string) (HelpPage, error) {
	t.Helper()
	raw, _, err := loop.dispatch(context.Background(), "read_help", []byte(args))
	var page HelpPage
	if err == nil {
		err = json.Unmarshal([]byte(raw), &page)
	}
	return page, err
}

// TestReadHelpPaging checks the defaults, explicit pages, clamping at the end
// of the file and 1-based line numbers.
func TestReadHelpPaging(t *testing.T) {
	loop := helpToolFixture(t)
	page, err := readHelp(t, loop, `{"id":"help/help-center"}`)
	if err != nil {
		t.Fatal(err)
	}
	if page.ID != "help/help-center" || page.Start != 1 || page.TotalLines < 10 || !page.Untrusted || page.Notice == "" {
		t.Fatalf("default page: %#v", page)
	}
	if len(page.Lines) != min(help.DefaultReadLines, page.TotalLines) || page.Lines[0].Line != 1 || !strings.HasPrefix(page.Lines[0].Text, "# ") {
		t.Fatalf("first lines: %#v", page.Lines[:min(3, len(page.Lines))])
	}
	second, err := readHelp(t, loop, `{"id":"help/help-center","start":2,"count":3}`)
	if err != nil || second.Start != 2 || len(second.Lines) != 3 || second.Lines[0].Line != 2 || second.Lines[0].Text != page.Lines[1].Text {
		t.Fatalf("second page: %#v %v", second, err)
	}
	// The last page is clamped to the end of the file.
	last := page.TotalLines
	tail, err := readHelp(t, loop, fmt.Sprintf(`{"id":"help/help-center","start":%d,"count":200}`, last))
	if err != nil || len(tail.Lines) != 1 || tail.Lines[0].Line != last {
		t.Fatalf("tail page: %#v %v", tail, err)
	}
	// The maximum count is accepted.
	big, err := readHelp(t, loop, `{"id":"help/help-center","start":1,"count":200}`)
	if err != nil || len(big.Lines) != min(help.MaxReadLines, big.TotalLines) {
		t.Fatalf("max page: %#v %v", big, err)
	}
	// A start past the end is an error naming the line count.
	if _, err := readHelp(t, loop, fmt.Sprintf(`{"id":"help/help-center","start":%d,"count":5}`, last+1)); err == nil {
		t.Fatal("accepted a start past the end")
	}
}

// TestReadHelpRefusesNonHelpIDs checks that only "help/" ids are readable, so
// a plugin skill in the same store can never be exposed, and that over-long
// ids are refused.
func TestReadHelpRefusesNonHelpIDs(t *testing.T) {
	ctx := context.Background()
	loop := helpToolFixture(t)
	if err := loop.skills.SeedBundle(ctx, []skills.CoreSkill{{ID: "weather", Version: "1", Text: "plugin skill text"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.skills.Get(ctx, "weather"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"weather", "help-center", "", "help/../weather", "help/" + strings.Repeat("x", skills.MaxIDBytes)} {
		if _, err := readHelp(t, loop, fmt.Sprintf(`{"id":%q}`, id)); err == nil {
			t.Errorf("accepted id %q", id)
		}
	}
}

// TestReadHelpMissingID checks an unknown help id comes back as plain
// feedback naming it.
func TestReadHelpMissingID(t *testing.T) {
	loop := helpToolFixture(t)
	_, err := readHelp(t, loop, `{"id":"help/no-such-file"}`)
	if err == nil || !strings.Contains(err.Error(), "help/no-such-file") {
		t.Fatalf("missing id: %v", err)
	}
}

// TestReadHelpArgumentLimits checks the page bounds and strict decoding.
func TestReadHelpArgumentLimits(t *testing.T) {
	loop := helpToolFixture(t)
	for _, bad := range []string{
		`{"id":"help/help-center","count":201}`,
		`{"id":"help/help-center","count":-5}`,
		`{"id":"help/help-center","start":-1}`,
		`{"id":"help/help-center","bogus":1}`,
		`{"id":null}`,
		`{}`,
		`"help/help-center"`,
	} {
		if _, err := readHelp(t, loop, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// TestReadHelpNeedsSkillsStore checks the tool refuses without a skills store.
func TestReadHelpNeedsSkillsStore(t *testing.T) {
	loop, _, _ := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{}, nil
	}), loopConfig())
	if _, err := readHelp(t, loop, `{"id":"help/help-center"}`); err == nil {
		t.Fatal("read_help ran without a skills store")
	}
}

// TestRunSurvivesUnknownHelpID checks a Loop.Run whose model calls read_help
// with an unknown id: the error is stored as a JSON error tool result and the
// run carries on to its answer instead of dying.
func TestRunSurvivesUnknownHelpID(t *testing.T) {
	ctx := context.Background()
	var calls int
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if calls == 1 {
			return ConversationTurn{Call: &ConversationCall{
				Name: "read_help", Arguments: []byte(`{"id":"help/no-such-file"}`),
			}}, nil
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Kind != "tool" || last.Name != "read_help" ||
			!strings.Contains(last.Content, `"error"`) || !strings.Contains(last.Content, "help/no-such-file") {
			t.Fatalf("model did not see the error feedback: %#v", last)
		}
		return ConversationTurn{Answer: "recovered"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	store := skills.New(db)
	if err := help.Seed(ctx, store, content.New(db)); err != nil {
		t.Fatal(err)
	}
	loop.skills = store
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hi"); err != nil {
		t.Fatal(err)
	}
	answer, err := loop.Run(ctx, id)
	if err != nil || answer != "recovered" {
		t.Fatalf("run: %q, %v", answer, err)
	}
}

// TestRunSurvivesPastEndHelpPage checks a read_help start past the end of the
// file is also plain feedback and the run carries on.
func TestRunSurvivesPastEndHelpPage(t *testing.T) {
	ctx := context.Background()
	var calls int
	model := conversationModelFunc(func(_ context.Context, req ConversationRequest) (ConversationTurn, error) {
		calls++
		if calls == 1 {
			return ConversationTurn{Call: &ConversationCall{
				Name: "read_help", Arguments: []byte(`{"id":"help/help-center","start":100000,"count":5}`),
			}}, nil
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Kind != "tool" || !strings.Contains(last.Content, `"error"`) || !strings.Contains(last.Content, "past the end") {
			t.Fatalf("model did not see the error feedback: %#v", last)
		}
		return ConversationTurn{Answer: "recovered"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	store := skills.New(db)
	if err := help.Seed(ctx, store, content.New(db)); err != nil {
		t.Fatal(err)
	}
	loop.skills = store
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "hi"); err != nil {
		t.Fatal(err)
	}
	answer, err := loop.Run(ctx, id)
	if err != nil || answer != "recovered" {
		t.Fatalf("run: %q, %v", answer, err)
	}
}
