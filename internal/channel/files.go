// This file validates original-file references and snapshots approved outgoing bytes.
package channel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"sort"
	"strconv"
	"strings"

	"falco/internal/contacts"
	"falco/internal/fileaccess"
	"falco/internal/pluginmeta"
	"falco/internal/timers"
)

// Outgoing limits count original bytes, before MIME's base64 expansion.
const (
	MaxSendFiles      = 8
	MaxSendFileBytes  = 20 << 20
	MaxSendTotalBytes = 20 << 20
)

// ErrFileChanged requires a fresh send request rather than replacing approved data.
var ErrFileChanged = errors.New("channel: attachment changed; create a new send request")

// Attachment errors distinguish unavailable, unsupported and oversized files.
var (
	ErrFileUnavailable = errors.New("channel: attachment unavailable")
	ErrFileUnsupported = errors.New("channel: attachment unsupported")
	ErrFileLimit       = errors.New("channel: attachment limit")
)

// FileResolver is the only way the adapter obtains original file bytes.
type FileResolver interface {
	Resolve(context.Context, fileaccess.Ref) (fileaccess.File, error)
}

// SendFile binds a typed source to the exact metadata and bytes being approved.
type SendFile struct {
	Source       string `json:"source"`
	ID           string `json:"id"`
	Name         string `json:"name,omitempty"`
	MIME         string `json:"mime,omitempty"`
	Size         int    `json:"size,omitempty"`
	SHA256       string `json:"sha256,omitempty"`
	Data         []byte `json:"-"`
	expectedSize *int
}

// fileRequest distinguishes an omitted expected size from an explicitly empty file.
type fileRequest struct {
	Source string `json:"source"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	MIME   string `json:"mime"`
	Size   *int   `json:"size"`
	SHA256 string `json:"sha256"`
}

// resolveFiles validates current sources and pins their complete metadata.
func (c *Client) resolveFiles(ctx context.Context, files []SendFile) error {
	if len(files) > MaxSendFiles {
		return fmt.Errorf("%w: %w", ErrFileLimit, invalid("at most %d attachments are allowed", MaxSendFiles))
	}
	if len(files) > 0 && c.opts.Files == nil {
		return fmt.Errorf("%w: %w", ErrFileUnavailable, ErrUnsupported)
	}
	total := 0
	seen := map[fileaccess.Ref]bool{}
	for i := range files {
		f := &files[i]
		ref := fileaccess.Ref{Source: f.Source, ID: f.ID}
		if (ref.Source != "library" && ref.Source != "attachment" && ref.Source != "artifact") ||
			strings.TrimSpace(ref.ID) == "" || len(ref.ID) > 256 || seen[ref] {
			return invalid("attachment %d needs a unique library, attachment or artifact reference", i+1)
		}
		seen[ref] = true
		current, err := c.opts.Files.Resolve(ctx, ref)
		if err != nil {
			return fmt.Errorf("%w: attachment %d: %w", ErrFileUnavailable, i+1, err)
		}
		if err := checkText("attachment name", current.Name, 255, false); err != nil {
			return err
		}
		if strings.TrimSpace(current.Name) == "" || strings.ContainsAny(current.Name, `/\`) {
			return invalid("attachment %d has an unsafe filename", i+1)
		}
		mediaType, _, err := mime.ParseMediaType(current.MIME)
		if err != nil || mediaType != current.MIME || strings.ContainsAny(current.MIME, "\r\n\x00") {
			return invalid("attachment %d has an invalid media type", i+1)
		}
		size := len(current.Data)
		if size > MaxSendFileBytes || size > MaxSendTotalBytes-total {
			return fmt.Errorf("%w: %w", ErrFileLimit, invalid("attachments exceed the size limit"))
		}
		total += size
		sum := sha256.Sum256(current.Data)
		digest := hex.EncodeToString(sum[:])
		if (f.Name != "" && f.Name != current.Name) || (f.MIME != "" && f.MIME != current.MIME) ||
			(f.Size != 0 && f.Size != size) || (f.SHA256 != "" && f.SHA256 != digest) {
			return fmt.Errorf("%w: attachment %d", ErrFileChanged, i+1)
		}
		if f.expectedSize != nil && *f.expectedSize != size {
			return fmt.Errorf("%w: attachment %d size", ErrFileChanged, i+1)
		}
		f.Name, f.MIME, f.Size, f.SHA256 = current.Name, current.MIME, size, digest
		f.Data = append([]byte{}, current.Data...)
	}
	return nil
}

// saveFilesTx atomically persists only validated snapshots beside their owner.
func saveFilesTx(ctx context.Context, tx *sql.Tx, table, column string, id int64, files []SendFile) error {
	if len(files) > MaxSendFiles {
		return invalid("too many attachment snapshots")
	}
	total := 0
	for i, f := range files {
		sum := sha256.Sum256(f.Data)
		if len(f.Data) != f.Size || f.Size > MaxSendFileBytes || f.Size > MaxSendTotalBytes-total ||
			hex.EncodeToString(sum[:]) != f.SHA256 {
			return fmt.Errorf("%w: invalid attachment snapshot", ErrFileChanged)
		}
		total += f.Size
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (`+column+`,position,data) VALUES (?,?,?)`, id, i, f.Data); err != nil {
			return fmt.Errorf("save attachment snapshot: %w", err)
		}
	}
	return nil
}

// marshalRawFields replaces selected message fields without decoding and
// re-escaping the remaining values.
func marshalRawFields(fields map[string]json.RawMessage) ([]byte, error) {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out bytes.Buffer
	out.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			out.WriteByte(',')
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		out.Write(encodedKey)
		out.WriteByte(':')
		if err := json.Compact(&out, fields[key]); err != nil {
			return nil, err
		}
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// loadFileData checks snapshot integrity without substituting current source bytes.
func (s *Store) loadFileData(ctx context.Context, table, column string, id int64, files []SendFile) error {
	rows, err := s.db.QueryContext(ctx, `SELECT position,data FROM `+table+` WHERE `+column+`=? ORDER BY position`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	n, total := 0, 0
	for rows.Next() {
		var position int
		var data []byte
		if err := rows.Scan(&position, &data); err != nil {
			return err
		}
		if position != n || n >= len(files) || n >= MaxSendFiles {
			return fmt.Errorf("%w: invalid stored attachment positions", ErrFileChanged)
		}
		f := &files[n]
		sum := sha256.Sum256(data)
		if len(data) != f.Size || len(data) > MaxSendFileBytes || len(data) > MaxSendTotalBytes-total ||
			hex.EncodeToString(sum[:]) != f.SHA256 {
			return fmt.Errorf("%w: invalid stored attachment bytes", ErrFileChanged)
		}
		total += len(data)
		f.Data = data
		n++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n != len(files) {
		return fmt.Errorf("%w: missing attachment snapshots", ErrFileChanged)
	}
	return nil
}

// Prepare snapshots a scheduled send in the timer's own creation transaction.
func (c *Client) Prepare(ctx context.Context, instanceID, op string, args []byte) (timers.Prepared, error) {
	inst, p, err := c.instance(ctx, instanceID)
	if err != nil {
		return timers.Prepared{}, err
	}
	class, ok := classOf(p.Meta, op)
	if !inst.Enabled || inst.ApprovedDigest != inst.PluginDigest || !ok ||
		!pluginmeta.AccessAllows(Adapter, inst.Access, class) {
		return timers.Prepared{}, ErrToolDenied
	}
	prepared := timers.Prepared{Args: args}
	if err := c.checkOperation(ctx, inst, p, op); err != nil {
		return timers.Prepared{}, err
	}
	if op != OpSend {
		return prepared, nil
	}
	m, err := parseSend(inst, p, args)
	if err != nil {
		return timers.Prepared{}, err
	}
	if err := c.checkReply(ctx, p, &m); err != nil {
		return timers.Prepared{}, err
	}
	for _, recipient := range m.Recipients {
		detail, err := c.store.Contacts.FindDetail(ctx, recipient.IdentifierType, recipient.Identifier)
		if errors.Is(err, contacts.ErrNotFound) {
			continue
		}
		if err != nil {
			return timers.Prepared{}, err
		}
		if detail.Status == StatusBlocked {
			return timers.Prepared{}, fmt.Errorf("%w: %s", ErrBlocked, recipient.Identifier)
		}
	}
	if err := c.resolveFiles(ctx, m.Attachments); err != nil {
		return timers.Prepared{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return timers.Prepared{}, err
	}
	changed := false
	var originalSubject string
	if subject, ok := fields["subject"]; ok {
		_ = json.Unmarshal(subject, &originalSubject)
	}
	if m.ReplyTo != 0 && originalSubject != m.Subject {
		subject, err := json.Marshal(m.Subject)
		if err != nil {
			return timers.Prepared{}, err
		}
		fields["subject"] = subject
		changed = true
	}
	if len(m.Attachments) > 0 {
		files, err := json.Marshal(m.Attachments)
		if err != nil {
			return timers.Prepared{}, err
		}
		fields["attachments"] = files
		changed = true
	}
	if changed {
		prepared.Args, err = marshalRawFields(fields)
		if err != nil {
			return timers.Prepared{}, err
		}
	}
	prepared.Save = func(ctx context.Context, tx *sql.Tx, id int64) error {
		for _, recipient := range m.Recipients {
			detail, _, err := c.store.Contacts.TouchTx(ctx, tx, inst.PluginID, inst.ID,
				recipient.IdentifierType, recipient.Identifier, recipient.Name, contacts.SourceOutbound)
			if err != nil {
				return err
			}
			if detail.Status == StatusBlocked {
				return fmt.Errorf("%w: %s", ErrBlocked, recipient.Identifier)
			}
		}
		return saveFilesTx(ctx, tx, "channel_timer_files", "timer_id", id, m.Attachments)
	}
	return prepared, nil
}

// transportFiles rechecks availability, limits and metadata, then loads approved bytes.
func (c *Client) transportFiles(ctx context.Context, m Message) ([]map[string]any, map[string][]byte, error) {
	if err := c.resolveFiles(ctx, m.Attachments); err != nil {
		return nil, nil, err
	}
	if len(m.Attachments) == 0 {
		return nil, nil, nil
	}
	if err := c.store.loadFileData(ctx, "channel_message_files", "message_id", m.ID, m.Attachments); err != nil {
		return nil, nil, err
	}
	inst, p, err := c.instance(ctx, m.InstanceID)
	if err != nil {
		return nil, nil, err
	}
	if !inst.Enabled {
		return nil, nil, ErrDisabled
	}
	if inst.ApprovedDigest != inst.PluginDigest {
		return nil, nil, ErrToolDenied
	}
	if !p.Meta.Attachments {
		return nil, nil, fmt.Errorf("%w: %w", ErrFileUnsupported, ErrUnsupported)
	}
	if err := c.checkOperation(ctx, inst, p, OpSend); err != nil {
		return nil, nil, err
	}
	for _, recipient := range m.Recipients {
		detail, err := c.store.Contacts.FindDetail(ctx, recipient.IdentifierType, recipient.Identifier)
		if err != nil {
			return nil, nil, err
		}
		if detail.Status != StatusApproved {
			return nil, nil, fmt.Errorf("%w: %s is no longer approved", ErrBlocked, recipient.Identifier)
		}
	}
	metadata := make([]map[string]any, 0, len(m.Attachments))
	data := make(map[string][]byte, len(m.Attachments))
	for i, f := range m.Attachments {
		token := strconv.Itoa(i)
		metadata = append(metadata, map[string]any{"token": token, "name": f.Name, "mime": f.MIME, "size": f.Size})
		data[token] = f.Data
	}
	return metadata, data, nil
}
