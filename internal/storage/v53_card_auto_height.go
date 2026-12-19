// This migration turns the old default card height into "fit the content".
// Before this step a card or saved template without a height was stored as 240,
// which cut most cards short and made them scroll. Such rows now get the
// automatic height (1600, see cards.AutoHeight). A card whose author really
// chose 240 is changed too; the cost is a taller card, never a lost one.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// migrateV53 resets height 240 to 1600 in cards and saved templates. The step
// can be repeated safely.
func migrateV53(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 53 {
		return nil
	}
	for _, stmt := range []string{
		`UPDATE cards SET height = 1600 WHERE height = 240`,
		`UPDATE agent_card_templates SET height = 1600 WHERE height = 240`,
		`PRAGMA user_version = 53`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 53: %w", err)
		}
	}
	return nil
}
