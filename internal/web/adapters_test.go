// This file tests the adapter page table: every built-in adapter must have a
// settings page, and the page rules the browser relies on hold.
package web

import (
	"testing"

	"falco/internal/pluginmeta"
)

// TestEveryAdapterHasAPage fails when an adapter is added without a page, so a
// new kind of plugin cannot end up with no settings.
func TestEveryAdapterHasAPage(t *testing.T) {
	seen := map[string]bool{}
	ids := map[string]bool{}
	for _, pg := range adapterPages {
		if !pluginmeta.IsAdapter(pg.Adapter) {
			t.Errorf("page %q names an unknown adapter %q", pg.ID, pg.Adapter)
		}
		if seen[pg.Adapter] || ids[pg.ID] {
			t.Errorf("adapter %q or page id %q is listed twice", pg.Adapter, pg.ID)
		}
		seen[pg.Adapter], ids[pg.ID] = true, true
		if pg.Title == "" || pg.Icon == "" || pg.Lede == "" || pg.Raw == "" {
			t.Errorf("page %q needs a title, icon, lede and raw path", pg.ID)
		}
		switch pg.Layout {
		case layoutProviders, layoutTools, layoutVoice:
		case layoutAccounts:
			if pg.Noun == "" || pg.RemoveNote == "" || (!pg.Grouped && (pg.Heading == "" || pg.Empty == "")) || pg.Raw != "/api/"+pg.ID {
				t.Errorf("accounts page %q is missing a noun, remove note, heading or empty text, or its raw path is not /api/%s", pg.ID, pg.ID)
			}
		default:
			t.Errorf("page %q has unknown layout %q", pg.ID, pg.Layout)
		}
	}
	for _, a := range pluginmeta.Adapters {
		if !seen[a] {
			t.Errorf("adapter %q has no settings page; add it to adapterPages", a)
		}
	}
}
