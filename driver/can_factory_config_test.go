package driver_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver"
)

// TestStorageDeclarationIsRefusedWhenItsIdentifierIsTooLong: the instance key is
// a part of the identifier. The longest identifier that the host takes is
// published, and one more byte in the key is refused with the configuration.
// The common projection is the profile that runs with a key of this length.
func TestStorageDeclarationIsRefusedWhenItsIdentifierIsTooLong(t *testing.T) {
	const most, common = 256, `{"profile":"growatt-bms-can-common"}`
	label := strings.Repeat("b", 128)
	plan := func(key, options string) error {
		_, err := driver.NewFactory().Plan(semdriver.Config{Instance: key, Enabled: true,
			Transport: json.RawMessage(`{"interface":"can0"}`), Options: json.RawMessage(options)})
		return err
	}
	for member, kind := range map[string]string{"system": "storage-system", "battery": "storage-battery"} {
		t.Run(member, func(t *testing.T) {
			members := `"` + member + `":"` + label + `"`
			key := strings.Repeat("k", most-len("can//"+kind+"/@"+label))
			for _, c := range append(storageCases(t), storageCase{name: "common", options: common}) {
				if err := errors.Join(plan(key, withOwners(c.options, members)), plan(key+"k", c.options)); err != nil {
					t.Errorf("%s: %v", c.name, err)
				}
				if err := plan(key+"k", withOwners(c.options, members)); err == nil || !strings.Contains(err.Error(), label) {
					t.Errorf("%s: an identifier of %d bytes: %v", c.name, most+1, err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
			defer cancel()
			site := openStorageSite(t, ctx, t.TempDir(), storageInstance{key: key, options: withOwners(common, members),
				records: [][]byte{socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 85, 99)}})
			captureStorageGraph(t, ctx, site, key).requireOwners(t, map[string]string{"can/" + key + "/" + kind + "/@" + label: "current 1"})
		})
	}
}

// TestUnscopedCommonRecordStatesTheDeclaration: the common projection without a
// selection decodes a record and publishes no fact, because its scope is
// unknown. The record still publishes the declaration. A record that the
// projection does not decode does not.
func TestUnscopedCommonRecordStatesTheDeclaration(t *testing.T) {
	const home, battery = "can/one/storage-system/@home", "can/one/storage-battery/@stack-a"
	ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
	defer cancel()
	keep := func(f *driver.Factory) semdriver.Factory { return f }
	site := openStorageSiteWith(t, ctx, t.TempDir(), keep,
		storageInstance{key: "one", options: `{"profile":"growatt-bms-can-common","system":"home","battery":"stack-a"}`})
	input := <-site.opened["can0"]
	awaitRecording(t, ctx, input.waiting)
	for n, raw := range [][]byte{
		socketRecord(0x7FF, 1, 2, 3, 4, 5, 6, 7, 8),
		socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 85),
		socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 85, 99),
	} {
		offerRecording(t, ctx, input, syntheticRecord{raw, uint64(n + 1), time.Duration(n+1) * time.Millisecond})
		g := captureStorageGraph(t, ctx, site, "one")
		if len(g.facts) != 0 {
			t.Fatalf("record %d gave the facts %v", n, g.facts)
		}
		if n < 2 {
			g.requireRelations(t)
			g.requireOwners(t, map[string]string{})
			continue
		}
		requireSystemBattery(t, g, home, battery, "home", "stack-a")
		g.requireOwners(t, map[string]string{home: "current 1", battery: "current 1"})
	}
}

// TestRestartWithdrawsAnAbsenceWithItsStorageSystem: another publisher states
// that the storage system has no inverter. The statement stays over a restart
// for as long as the options state the system. It leaves the graph with the
// system, also on a silent interface, and does not hold up the withdrawal.
func TestRestartWithdrawsAnAbsenceWithItsStorageSystem(t *testing.T) {
	const home, battery = "can/one/storage-system/@home", "can/one/storage-battery/@stack-a"
	for _, c := range storageCases(t) {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
			defer cancel()
			state := t.TempDir()
			for n, step := range []struct {
				members  string
				records  [][]byte
				absences int
				owners   map[string]string
			}{
				{`"system":"home","battery":"stack-a"`, [][]byte{c.record}, 1, map[string]string{home: "current 1", battery: "current 1"}},
				{`"system":"home"`, [][]byte{c.record}, 1, map[string]string{home: "current 1", battery: "withdrawn 2"}},
				{``, nil, 0, map[string]string{home: "withdrawn 2", battery: "withdrawn 2"}},
			} {
				sessions := make(chan semdriver.Session, 1)
				site := openStorageSiteWith(t, ctx, state, func(f *driver.Factory) semdriver.Factory { return sessionFactory{f, sessions} },
					storageInstance{key: "one", options: withOwners(c.options, step.members)})
				site.feed(t, ctx, "can0", step.records)
				if n == 0 {
					stateIndependently(t, ctx, <-sessions, func(b *semreg.PublicationBatch, evidence []semreg.EvidenceRef, origin semreg.OriginRef) {
						b.AbsenceUpserts = []semreg.RelationAbsence{{
							Definition: semreg.CoreElement("relation.storage_system_inverter", "1.0.0"), Resource: home,
							Side: semreg.AbsenceFrom, State: semreg.LinkQualified, BasisClass: semreg.RelationConfiguration,
							Basis: evidence, Origin: origin, Revision: "1",
						}}
					})
				}
				g := captureStorageGraph(t, ctx, site, "one")
				if len(g.absences) != step.absences {
					t.Errorf("step %d: absence statements %+v, want %d", n, g.absences, step.absences)
				}
				g.requireOwners(t, step.owners)
				if n == 0 {
					g.requireRelations(t, [2]string{home, battery})
				} else {
					g.requireRelations(t)
				}
				if err := site.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
