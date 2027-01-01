// SPDX-License-Identifier: Apache-2.0
package account

import (
	"reflect"
	"testing"

	"github.com/asterfield-dev/maply/internal/db"
	"github.com/asterfield-dev/maply/internal/oidc"
)

// A sign-out of everything names what the person had, news of their sign-ins
// what they have and which news it is, and a sign-out of one browser nobody.
func TestWhatAnEventSaysOfAPerson(t *testing.T) {
	const ways = `"telegram_id":1,"telegram_ids":[1,2],"google_sub":["g"],"identities_version":5`
	for _, c := range []struct {
		name string
		ev   oidc.Event
		want db.AsterfieldEvent
	}{
		{"out of everything", oidc.Event{Type: EventSignOut, Body: []byte(`{"telegram_ids":[1,2],"google_sub":["g"]}`)},
			db.AsterfieldEvent{Kind: db.AsterfieldSignOut, Person: db.AsterfieldPerson{TelegramIDs: []int64{1, 2}, GoogleSubs: []string{"g"}}}},
		{"disconnected", oidc.Event{Type: EventSignOut, Body: []byte(`{"disconnected":true,"telegram_ids":[2],"google_sub":[]}`)},
			db.AsterfieldEvent{Kind: db.AsterfieldDisconnected, Person: db.AsterfieldPerson{TelegramIDs: []int64{2}, GoogleSubs: []string{}}}},
		{"one browser", oidc.Event{Type: EventSignOut, SID: "sid", Body: []byte(`{"own":true,` + ways + `}`)},
			db.AsterfieldEvent{Kind: db.AsterfieldSignOut, SID: "sid"}},
		{"news", oidc.Event{Type: EventIdentities, Body: []byte(`{` + ways + `}`)},
			db.AsterfieldEvent{Kind: db.AsterfieldIdentities, Person: db.AsterfieldPerson{TelegramIDs: []int64{1, 2}, GoogleSubs: []string{"g"}, Version: 5}}},
		{"joined", oidc.Event{Type: EventMerged, Body: []byte(`{"from":"other",` + ways + `}`)},
			db.AsterfieldEvent{Kind: db.AsterfieldMerged, From: "other", Person: db.AsterfieldPerson{TelegramIDs: []int64{1, 2}, GoogleSubs: []string{"g"}, Version: 5}}},
	} {
		if got, err := asterfieldEvent(&c.ev); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v, %v\nwant %+v", c.name, got, err, c.want)
		}
	}
}
