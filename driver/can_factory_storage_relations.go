package driver

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
)

// The storage mapping gate states one relation, from a storage system to a
// battery, on the operator's statement alone. Both ends exist only where the
// operator names them in the options of an instance, and their home is the asset
// of that instance: an equal label in another instance names another resource.
// No pack is an end of the relation, and no anchor has an owner as its parent.
const (
	ownerLabelBytes                               = 128
	ownerEvidenceContract  semreg.ContractVersion = "helianthus.configuration/v1"
	ownerEvidenceKind      semreg.DefinitionID    = "evidence.configuration"
	ownerEvidenceSeparator                        = "\x00"

	// ownerLabelMark starts the last segment of an owner's identifier. The last
	// segment of every other identifier starts with a letter or a digit, so an
	// owner never has the identifier of a pack of another instance.
	ownerLabelMark = "@"

	// A refused withdrawal is sent again after these delays, which are those of
	// a refused start.
	withdrawalRetryDelay    = time.Second
	withdrawalRetryMaxDelay = 30 * time.Second

	kindStorageSystem semreg.DefinitionID = "resource.storage_system"
	kindBattery       semreg.DefinitionID = "resource.battery"
)

// validateStorageOwners checks the operator's labels. An empty label names no
// owner. The options decoder refuses a repeated member before this check.
func validateStorageOwners(o Options) error {
	for _, member := range []struct{ name, label string }{{"system", o.System}, {"battery", o.Battery}} {
		switch {
		case member.label == "":
		case o.Profile == ProfileGree:
			return fmt.Errorf("options: %s does not apply to profile %q", member.name, ProfileGree)
		case len(member.label) > ownerLabelBytes || !identityPart.MatchString(member.label):
			return fmt.Errorf("options: %s %q is not a valid label", member.name, member.label)
		}
	}
	return nil
}

// validateOwnerIdentifiers checks the identifiers that the labels give with the
// key of the instance. The host refuses an identifier that is too long, and
// would refuse the declaration with every record.
func validateOwnerIdentifiers(key semdriver.InstanceKey, o Options) error {
	for _, resource := range declaredOwners(key, o).resources {
		if err := resource.ResourceID.Validate(); err != nil {
			return fmt.Errorf("options: the label %q gives an identifier of %d bytes for %s, which is not valid: %w",
				*resource.Anchor.Slot, len(resource.ResourceID), resource.Kind, err)
		}
	}
	return nil
}

// storageOwners is the part of a batch that states the declared storage system
// and battery. The absences are only read: the driver states none.
type storageOwners struct {
	resources          []semreg.Resource
	relations          []semreg.RelationInstance
	absences           []semreg.RelationAbsence
	withdrawals        []semreg.RelationKey
	absenceWithdrawals []semreg.RelationAbsenceKey
	// waiting is set while an owner that the options no longer state stays,
	// because a native record names it.
	waiting bool
}

func (o storageOwners) empty() bool {
	return len(o.resources)+len(o.relations)+len(o.withdrawals)+len(o.absenceWithdrawals) == 0
}

func ownerPrefix(key semdriver.InstanceKey, kind IdentityKind) string {
	return "can/" + string(key) + "/" + string(kind) + "/" + ownerLabelMark
}

// declaredOwners is the graph that the options of one instance state: each named
// owner, and the relation of every stated row whose two ends are both named.
func declaredOwners(key semdriver.InstanceKey, o Options) storageOwners {
	var out storageOwners
	named := map[semreg.DefinitionID]semreg.ResourceID{}
	for _, owner := range []struct {
		kind   semreg.DefinitionID
		class  semreg.AnchorClass
		prefix string
		label  string
	}{
		{kindBattery, semreg.AnchorEquipment, ownerPrefix(key, IdentityStorageBattery), o.Battery},
		{kindStorageSystem, semreg.AnchorFunction, ownerPrefix(key, IdentityStorageSystem), o.System},
	} {
		if owner.label == "" {
			continue
		}
		id := semreg.ResourceID(owner.prefix + owner.label)
		origin := ownerOrigin(key, string(owner.kind), string(id))
		named[owner.kind] = id
		out.resources = append(out.resources, semreg.Resource{
			ResourceID: id, Kind: owner.kind,
			Anchor: semreg.ResourceAnchor{
				Class: owner.class, Basis: semreg.AnchorOperatorSlot,
				Slot: textPtr(owner.label), Evidence: origin.Evidence,
			},
			State: semreg.ResourceCurrent, Origin: origin, Revision: "1",
		})
	}
	for _, row := range bms.RelationRows() {
		from, to := named[row.From], named[row.To]
		if !row.Stated || from == "" || to == "" {
			continue
		}
		origin := ownerOrigin(key, string(row.Definition.ID), string(from), string(to))
		out.relations = append(out.relations, semreg.RelationInstance{
			Definition: semreg.PackElement(row.Definition), From: from, To: to,
			State: semreg.LinkQualified, BasisClass: row.Basis, Basis: origin.Evidence,
			Origin: origin, Revision: "1",
		})
	}
	return out
}

// ownerOrigin is the operator's statement of one record. Its evidence is the
// digest of what the statement names, so it is the same on every start.
func ownerOrigin(key semdriver.InstanceKey, statement ...string) semreg.OriginRef {
	sum := sha256.Sum256([]byte(strings.Join(statement, ownerEvidenceSeparator)))
	return semreg.OriginRef{
		OriginID: ownerOriginID(key), Kind: semreg.OriginOperator,
		Evidence: []semreg.EvidenceRef{{
			Owner: "driver.canbusreg", Kind: ownerEvidenceKind, Digest: semreg.Digest(fmt.Sprintf("sha256:%x", sum)),
			Contract: ownerEvidenceContract, Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
		}},
	}
}

func ownerOriginID(key semdriver.InstanceKey) semreg.OriginID {
	return semreg.OriginID("origin.operator." + string(key))
}

// dueOwners is what this session still has to publish of the declaration. The
// host keeps an operator's record across sessions until it is withdrawn, so a
// record it holds is left alone and one the options no longer state is
// withdrawn. A capture that fails leaves the declaration for the next batch.
func (i *instance) dueOwners(ctx context.Context, session semdriver.Session) storageOwners {
	if i.ownersPublished || i.config.Options.Profile == ProfileGree {
		return storageOwners{}
	}
	held, ok := i.heldOwners(ctx, session)
	if !ok {
		return storageOwners{}
	}
	declared := declaredOwners(i.key, i.config.Options)
	due := unstatedOwners(i.key, held, declared)
	for _, resource := range declared.resources {
		at := slices.IndexFunc(held.resources, func(old semreg.Resource) bool { return old.ResourceID == resource.ResourceID })
		if at >= 0 {
			if held.resources[at].State == semreg.ResourceCurrent {
				continue
			}
			resource.Revision = nextGreeRevision(held.resources[at].Revision)
		}
		due.resources = append(due.resources, resource)
	}
	for _, relation := range declared.relations {
		if !hasRelation(held.relations, relation) {
			due.relations = append(due.relations, relation)
		}
	}
	i.ownersPublished = due.empty()
	return due
}

// unstatedOwners is the withdrawal of each held owner that the options no longer
// state, with every held relation and absence statement that names it: the host
// keeps neither for a withdrawn resource. One that names only resources that
// stay is left alone, because another publisher of the asset can have stated it.
// The host takes the withdrawal of a native record only from its own source, and
// this driver states none. An owner that a native record names therefore waits
// until that record has ended, and only this instance's own relation leaves it.
func unstatedOwners(key semdriver.InstanceKey, held, declared storageOwners) storageOwners {
	var due storageOwners
	waiting := map[semreg.ResourceID]bool{}
	for _, old := range held.resources {
		stated := slices.ContainsFunc(declared.resources, func(one semreg.Resource) bool { return one.ResourceID == old.ResourceID })
		switch {
		case stated || old.State != semreg.ResourceCurrent:
		case held.nativelyNamed(old.ResourceID):
			waiting[old.ResourceID], due.waiting = true, true
		default:
			old.State, old.Revision = semreg.ResourceWithdrawn, nextGreeRevision(old.Revision)
			due.resources = append(due.resources, old)
		}
	}
	withdrawn := func(id semreg.ResourceID) bool {
		return slices.ContainsFunc(due.resources, func(one semreg.Resource) bool { return one.ResourceID == id })
	}
	for _, old := range held.relations {
		own := old.Origin.OriginID == ownerOriginID(key) && (waiting[old.From] || waiting[old.To])
		if own || withdrawn(old.From) || withdrawn(old.To) {
			due.withdrawals = append(due.withdrawals, relationKey(old))
		}
	}
	for _, old := range held.absences {
		if withdrawn(old.Resource) {
			due.absenceWithdrawals = append(due.absenceWithdrawals,
				semreg.RelationAbsenceKey{Definition: old.Definition, Resource: old.Resource, Side: old.Side})
		}
	}
	return due
}

// nativelyNamed reports whether a relation or an absence statement with a native
// basis names the resource.
func (o storageOwners) nativelyNamed(id semreg.ResourceID) bool {
	return slices.ContainsFunc(o.relations, func(one semreg.RelationInstance) bool {
		return one.BasisClass != semreg.RelationConfiguration && (one.From == id || one.To == id)
	}) || slices.ContainsFunc(o.absences, func(one semreg.RelationAbsence) bool {
		return one.BasisClass != semreg.RelationConfiguration && one.Resource == id
	})
}

// startOwnerWithdrawal withdraws, before the first record is received, what the
// options no longer state. A withdrawal that the host refuses, or that waits for
// a native record of another source to end, is sent again beside the receive loop, because a silent interface has no record to send it
// with and a Gree record does not state owners. The result ends the attempts and
// waits for the last one.
func (i *instance) startOwnerWithdrawal(ctx context.Context, session semdriver.Session) (stop func()) {
	if i.withdrawUnstatedOwners(ctx, session) {
		return func() {}
	}
	wait := i.clock.Wait
	if wait == nil {
		wait = waitCadence
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		delay := withdrawalRetryDelay
		for wait(ctx, delay) == nil && !i.withdrawUnstatedOwners(ctx, session) {
			delay = min(2*delay, withdrawalRetryMaxDelay)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// withdrawUnstatedOwners withdraws what the options no longer state. It is true
// when nothing is left to withdraw. The host keeps an operator's record across
// sessions, and the profile can have changed too, so this applies to every
// profile.
func (i *instance) withdrawUnstatedOwners(ctx context.Context, session semdriver.Session) bool {
	i.publishing.Lock()
	defer i.publishing.Unlock()
	if session == nil || session.Publisher() == nil || i.withdrawn() {
		return true
	}
	held, ok := i.heldOwners(ctx, session)
	if !ok {
		return false
	}
	due := unstatedOwners(i.key, held, declaredOwners(i.key, i.config.Options))
	return (due.empty() || i.commitOwnersAlone(ctx, session, due)) && !due.waiting
}

// publishOwners publishes what is due of the declaration without an observation,
// for a record whose values are all native members.
func (i *instance) publishOwners(ctx context.Context, session semdriver.Session) {
	if due := i.dueOwners(ctx, session); !due.empty() {
		i.ownersPublished = i.commitOwnersAlone(ctx, session, due)
	}
}

// commitOwnersAlone commits the owners in a batch of their own.
func (i *instance) commitOwnersAlone(ctx context.Context, session semdriver.Session, due storageOwners) bool {
	batch, err := session.Prepare(func(b *semreg.PublicationBatch) {
		if !i.sourcePublished {
			b.SourceUpserts = []semreg.SourceDescriptor{
				publicationSource(string(i.key), i.config.Options.Profile, b.SourceID, b.SourceEpochID, b.ObservedAt),
			}
		}
		b.ResourceUpserts, b.RelationUpserts = inResourceOrder(due.resources), due.relations
		b.RelationWithdrawals, b.AbsenceWithdrawals = due.withdrawals, due.absenceWithdrawals
	})
	if err != nil || !commitPublication(ctx, session, batch, nil) {
		return false
	}
	i.sourcePublished = true
	return true
}

// inResourceOrder is one list of the resources in the order of their
// identifiers. The host refuses a batch with another order.
func inResourceOrder(resources []semreg.Resource, more ...semreg.Resource) []semreg.Resource {
	all := slices.Concat(resources, more)
	slices.SortFunc(all, func(a, b semreg.Resource) int { return cmp.Compare(a.ResourceID, b.ResourceID) })
	return all
}

func hasRelation(relations []semreg.RelationInstance, one semreg.RelationInstance) bool {
	return slices.ContainsFunc(relations, func(other semreg.RelationInstance) bool { return relationKey(other) == relationKey(one) })
}

func relationKey(relation semreg.RelationInstance) semreg.RelationKey {
	return semreg.RelationKey{Definition: relation.Definition, From: relation.From, To: relation.To}
}

// heldOwners is the storage systems and batteries of this instance that the host
// holds, and the relations and absence statements of the same asset that name
// one. The capture has the
// assets of other instances too, and the key of one can continue the prefix of
// this one. A label has no separator, so only the last segment is compared.
func (i *instance) heldOwners(ctx context.Context, session semdriver.Session) (storageOwners, bool) {
	var held storageOwners
	input := session.SemanticInput()
	if input == nil {
		return held, true
	}
	cut, err := input.Capture(ctx, semdriver.Filter{})
	if err != nil {
		return held, false
	}
	own := func(id semreg.ResourceID, kind IdentityKind) bool {
		label, found := strings.CutPrefix(string(id), ownerPrefix(i.key, kind))
		return found && identityPart.MatchString(label)
	}
	owner := func(resource semreg.Resource) bool {
		return (resource.Kind == kindStorageSystem && own(resource.ResourceID, IdentityStorageSystem)) ||
			(resource.Kind == kindBattery && own(resource.ResourceID, IdentityStorageBattery))
	}
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			if owner(resource) {
				held.resources = append(held.resources, resource)
			}
		}
		named := func(ids ...semreg.ResourceID) bool {
			return slices.ContainsFunc(snapshot.Resources, func(one semreg.Resource) bool {
				return owner(one) && slices.Contains(ids, one.ResourceID)
			})
		}
		for _, relation := range snapshot.Relations {
			if named(relation.From, relation.To) {
				held.relations = append(held.relations, relation)
			}
		}
		for _, absence := range snapshot.RelationAbsences {
			if named(absence.Resource) {
				held.absences = append(held.absences, absence)
			}
		}
	}
	return held, true
}

// commitOwners commits the batch together with what is due of the declaration.
// It is false when nothing is due or the host refuses the batch: the caller then
// commits the batch alone, so the observations of the frame are not lost with
// the declaration, which stays due.
func (i *instance) commitOwners(ctx context.Context, session semdriver.Session, batch semreg.PublicationBatch, samples []semdriver.Sample) bool {
	due := i.dueOwners(ctx, session)
	if due.empty() {
		return false
	}
	batch.ResourceUpserts = inResourceOrder(batch.ResourceUpserts, due.resources...)
	batch.RelationUpserts, batch.RelationWithdrawals = due.relations, due.withdrawals
	batch.AbsenceWithdrawals = due.absenceWithdrawals
	digest, err := batch.ComputedDigest()
	if err != nil {
		return false
	}
	batch.BatchDigest = digest
	i.ownersPublished = commitPublication(ctx, session, batch, samples)
	return i.ownersPublished
}
