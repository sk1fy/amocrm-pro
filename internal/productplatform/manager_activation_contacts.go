package productplatform

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const visibleActivationContacts = `
	FROM platform_manager.installation_contacts contact
	JOIN platform_manager.installations inst ON inst.id=contact.episode_id
	JOIN platform_manager.visible_accounts account ON account.account_id=inst.account_id`

func readActivationPhone(ctx context.Context, tx pgx.Tx, episode *uuid.UUID) (*string, error) {
	if episode == nil {
		return nil, nil
	}
	var phone string
	err := tx.QueryRow(ctx, `SELECT contact.phone`+visibleActivationContacts+`
		WHERE contact.episode_id=$1`, *episode).Scan(&phone)
	if err != nil {
		return nil, accountReadError(err)
	}
	return &phone, nil
}

func loadActivationPhoneAccountCounts(ctx context.Context, tx pgx.Tx, items []managerInstallation) error {
	episodes := make([]uuid.UUID, 0, len(items))
	for _, item := range items {
		if item.Contact != nil {
			episodes = append(episodes, item.ID)
		}
	}
	if len(episodes) == 0 {
		return nil
	}
	// Recheck the episode contact's visibility before adding live counts to
	// a page of an older installation snapshot.
	rows, err := tx.Query(ctx, `
		WITH sources AS MATERIALIZED (
			SELECT contact.episode_id,contact.phone`+visibleActivationContacts+`
			WHERE contact.episode_id=ANY($1)
		), counts AS (
			SELECT contact.phone,count(DISTINCT inst.account_id)::integer AS total`+visibleActivationContacts+`
			WHERE contact.phone IN (SELECT phone FROM sources) GROUP BY contact.phone
		)
		SELECT sources.episode_id,sources.phone,counts.total FROM sources JOIN counts USING(phone)`, episodes)
	if err != nil {
		return err
	}
	var episode uuid.UUID
	type phoneCount struct {
		phone string
		total int
	}
	var match phoneCount
	byEpisode := make(map[uuid.UUID]phoneCount, len(episodes))
	_, err = pgx.ForEachRow(rows, []any{&episode, &match.phone, &match.total}, func() error {
		byEpisode[episode] = match
		return nil
	})
	if err != nil {
		return err
	}
	for i := range items {
		item := &items[i]
		if count, ok := byEpisode[item.ID]; ok && item.Contact != nil && count.phone == item.Contact.Phone {
			item.ActivationPhoneAccountCount = &count.total
		}
	}
	return nil
}
