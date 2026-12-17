// This file connects the plugin helpers ctx.records.put/get/delete/list to the
// record store bound to the calling plugin instance.
package pluginrt

import (
	"encoding/json"
)

// maxRecordListBytes caps one list reply so a plugin cannot build a huge response.
const maxRecordListBytes = 1 << 20

// handleRecords decodes one records call and forwards it to the bound store.
// It adds no rules of its own: the store checks collections, fields, sizes and
// quota. Error text from the store never contains field values.
func (d *callDispatcher) handleRecords(op string, payload []byte) ([]byte, error) {
	var arg struct {
		Collection string         `json:"collection"`
		ID         string         `json:"id"`
		Fields     map[string]any `json:"fields"`
		After      string         `json:"after"`
		Limit      int            `json:"limit"`
	}
	if err := json.Unmarshal(payload, &arg); err != nil {
		return nil, ErrInvalidCall
	}
	store := d.call.Records
	switch op {
	case "ctx.records.put":
		if arg.Fields == nil {
			return nil, ErrInvalidCall
		}
		if err := store.Put(d.ctx, arg.Collection, arg.ID, arg.Fields); err != nil {
			return nil, err
		}
		return []byte(`{"ok":true}`), nil
	case "ctx.records.get":
		fields, ok, err := store.Get(d.ctx, arg.Collection, arg.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return []byte(`{"fields":null}`), nil
		}
		return json.Marshal(struct {
			Fields map[string]any `json:"fields"`
		}{Fields: fields})
	case "ctx.records.delete":
		deleted, err := store.Delete(d.ctx, arg.Collection, arg.ID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			Deleted bool `json:"deleted"`
		}{Deleted: deleted})
	case "ctx.records.list":
		list, err := store.List(d.ctx, arg.Collection, arg.After, arg.Limit)
		if err != nil {
			return nil, err
		}
		if list == nil {
			list = []RecordEntry{}
		}
		out, err := json.Marshal(struct {
			Records []RecordEntry `json:"records"`
		}{Records: list})
		if err != nil || len(out) > maxRecordListBytes {
			return nil, ErrInvalidCall
		}
		return out, nil
	default:
		return nil, ErrPermissionDenied
	}
}
