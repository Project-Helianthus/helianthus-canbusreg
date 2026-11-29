// Package driver is the public constructor package of the CAN driver. It
// exports one factory that plans one instance per configured CAN interface and
// profile and opens each interface only through the CAN transport receiver.
package driver

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/periodic"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
)

// Kind is the driver kind of every instance this factory plans.
const Kind semdriver.DriverKind = "canbusreg"

const (
	transportProvider     = "helianthus-canbus"
	transportAccessDomain = "socketcan"
)

type openFunc func(string) (receiver.Receiver, error)

// writeFunc opens the transport writer for one interface. The pinned receiver
// has no Submit method, so a PCS or LINK command uses this writer.
type writeFunc func(string) (periodic.Sender, error)

// Factory is the SemReg driver factory of the CAN driver.
type Factory struct {
	mu      sync.Mutex
	planned map[semdriver.InstanceKey]InstanceConfig
	open    openFunc
	write   writeFunc
}

// NewFactory returns the CAN driver factory. Instances open their interface
// through receiver.Open and, for a PCS, LINK or Gree profile, the transport writer.
func NewFactory() *Factory {
	return &Factory{planned: map[semdriver.InstanceKey]InstanceConfig{}, open: receiver.Open, write: socketCANWriter}
}

func socketCANWriter(name string) (periodic.Sender, error) {
	return periodic.OpenSocketCAN(name, func() time.Duration { return receiver.MonotonicAt(time.Now()) })
}

// Descriptor returns the families the factory declares.
func (f *Factory) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{Kinds: []semdriver.DriverKind{Kind}}
}

// Plan plans one instance for one enabled configuration. It dials nothing.
func (f *Factory) Plan(c semdriver.Config) ([]semdriver.InstancePlan, error) {
	if err := semdriver.InstanceKey(c.Instance).Validate(); err != nil {
		return nil, err
	}
	if !c.Enabled {
		return nil, nil
	}
	if !Owns(c.Transport, c.Options) {
		return nil, nil
	}
	config, err := ParseConfig(c.Transport, c.Options)
	if err != nil {
		return nil, err
	}
	plan := semdriver.InstancePlan{
		Driver:   Kind,
		Instance: semdriver.InstanceKey(c.Instance),
		Transports: []semdriver.TransportClaim{{
			Provider: transportProvider, ConfigKey: config.Interface,
			AccessDomain: transportAccessDomain, Share: semdriver.ShareSerialized,
		}},
	}
	if err := plan.Validate(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.planned[plan.Instance] = config
	f.mu.Unlock()
	return []semdriver.InstancePlan{plan}, nil
}

// Construct builds one planned instance. It opens nothing.
func (f *Factory) Construct(_ context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	if err := plan.Validate(); err != nil {
		return nil, err
	}
	if plan.Driver != Kind {
		return nil, fmt.Errorf("plan is for driver %q, not %q", plan.Driver, Kind)
	}
	f.mu.Lock()
	config, ok := f.planned[plan.Instance]
	f.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("instance %q was not planned by this factory", plan.Instance)
	}
	return &instance{key: plan.Instance, config: config, open: f.open, write: f.write}, nil
}

type decoder func(canbusreg.Evidence) (any, bool)

type instance struct {
	key    semdriver.InstanceKey
	config InstanceConfig
	open   openFunc
	write  writeFunc

	mu       sync.Mutex
	started  bool
	fenced   bool
	bound    canbus.InterfaceIdentity
	session  semdriver.Session
	cancel   context.CancelFunc
	recv     receiver.Receiver
	done     chan struct{}
	latest   any
	received uint64
	skipped  uint64
	err      error
	// send is the path opened for a PCS, LINK or Gree receiver that can submit a
	// frame. ownsSend is set only for that path, so Stop leaves a path the
	// caller opened through OpenSend running. closeSend waits for a Submit
	// already in flight. closeWriter releases a writer this instance opened,
	// once, after that wait. A sender borrowed from the receiver has no
	// closeWriter. PCS and LINK close that receiver after the wait. Gree
	// closes it first: its Submit returns only after Close. A deadline during
	// Submit leaves both in place.
	send        *Path
	ownsSend    bool
	closeSend   func(context.Context) error
	closeWriter func() error
	// stopWait is closed when the close finishes. A later Stop waits on it.
	// stopSettled is set only after that close finishes, so a deadline that
	// expires while Submit or the receive loop is still running is not
	// replayed as the final report. That close keeps running after the
	// deadline: the instance is dropped after the unconfirmed report, and
	// nothing else closes the receiver. stopping makes the namespace answer
	// unavailable from the moment the close begins. A Stop before Start
	// records none of this.
	stopWait    chan struct{}
	stopSettled bool
	stopReport  semdriver.CloseReport
	stopErr     error
	stopping    bool
	// suppressRaw drops raw retention while the receive loop is running and
	// raw.documents is not registered. While it is registered, a PCS or LINK
	// instance keeps at most rawDocumentWindow records that belong to its
	// opened interface, including a frame that decodes to no row. Another
	// profile keeps every admitted record. A direct observation before Start
	// uses the same retention.
	suppressRaw bool
}

var (
	errExtendedSelection = errors.New("extended command is not the configured selection")
	errInstanceWithdrawn = errors.New("instance withdrawn")
)

func (i *instance) newDecoder(identity canbus.InterfaceIdentity) (decoder, error) {
	switch i.config.Options.Profile {
	case ProfileV104:
		replay, ok := canbusreg.NewGrowattLowVoltageBMSV104QualificationReplay(identity)
		if !ok {
			return nil, errors.New("invalid interface for the V1.04 profile")
		}
		return func(e canbusreg.Evidence) (any, bool) { return replay.Apply(e) }, nil
	case ProfileV108:
		profile, err := canbusreg.NewGrowattBMSProfile(identity, canbusreg.BMSRevisionV108)
		if err != nil {
			return nil, err
		}
		registry := canbusreg.NewRegistry(profile)
		return func(e canbusreg.Evidence) (any, bool) {
			c := registry.Classify(e)
			return c.Projection, c.Projection != nil
		}, nil
	case ProfileCommon:
		projector, err := i.config.Options.commonProjector(identity, i.config.Interface)
		if err != nil {
			return nil, err
		}
		return func(e canbusreg.Evidence) (any, bool) { return projector.Apply(e) }, nil
	case ProfileMonitor:
		monitor, ok := canbusreg.NewGrowattMonitorAddressed(identity)
		if !ok {
			return nil, errors.New("invalid interface for the monitor profile")
		}
		return func(e canbusreg.Evidence) (any, bool) { return monitor.Apply(e) }, nil
	case ProfilePCS, ProfileLINK, ProfileGree:
		return i.projectDecoder(identity)
	}
	return nil, fmt.Errorf("unsupported profile %q", i.config.Options.Profile)
}

// Start opens the configured interface through the CAN transport receiver and
// feeds every received record to the instance's own decoder and row publisher.
func (i *instance) Start(ctx context.Context, session semdriver.Session) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.started {
		return errors.New("instance already started")
	}
	if i.fenced {
		return errInstanceWithdrawn
	}
	recv, err := i.open(i.config.Interface)
	if err != nil {
		return fmt.Errorf("open %s: %w", i.config.Interface, err)
	}
	identity := recv.Identity()
	if identity.Name() != i.config.Interface {
		_ = recv.Close()
		return fmt.Errorf("receiver bound %q, configured %q", identity.Name(), i.config.Interface)
	}
	if len(i.config.Context) > 0 && identity.Index() != i.config.Context[0].InterfaceIndex {
		_ = recv.Close()
		return fmt.Errorf("receiver bound index %d, configured index %d", identity.Index(), i.config.Context[0].InterfaceIndex)
	}
	decode, err := i.newDecoder(identity)
	if err != nil {
		_ = recv.Close()
		return err
	}
	path, owns, err := i.openProjectSend(identity, recv)
	if err != nil {
		_ = recv.Close()
		return err
	}
	if err := i.registerSession(session); err != nil {
		if owns {
			path.Stop()
		}
		i.releaseSend()
		_ = recv.Close()
		return err
	}
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	i.started, i.cancel, i.recv, i.done, i.session = true, cancel, recv, make(chan struct{}), session
	i.bound = identity
	i.send, i.ownsSend, i.suppressRaw = path, owns, !i.rawDocumentsBound()
	if i.config.Options.Profile == ProfileGree {
		i.noteBridge(session)
		i.rebindGreePath(path)
	}
	go i.run(loopCtx, recv, decode, i.done)
	return nil
}

// openProjectSend opens a command path for a PCS, LINK or Gree instance. The pinned
// receiver exposes no Submit method, so the default factory opens the
// transport writer. A source that already submits keeps that sender. A
// receive-only source with no writer leaves the command rows unbound.
func (i *instance) openProjectSend(identity canbus.InterfaceIdentity, recv receiver.Receiver) (*Path, bool, error) {
	profile := i.config.Options.Profile
	if profile != ProfilePCS && profile != ProfileLINK && profile != ProfileGree {
		return nil, false, nil
	}
	clock := Clock{Now: func() time.Duration { return receiver.MonotonicAt(time.Now()) }}
	if sender, ok := recv.(periodic.Sender); ok {
		gate := &submitGate{inner: sender}
		path, err := NewPath(i.config, identity, gate, clock)
		if err != nil {
			return nil, false, err
		}
		i.closeSend = gate.finish
		return path, true, nil
	}
	if i.write == nil {
		return nil, false, nil
	}
	sender, err := i.write(identity.Name())
	if err != nil {
		return nil, false, err
	}
	gate := &submitGate{inner: sender}
	path, err := NewPath(i.config, identity, gate, clock)
	if err != nil {
		releaseWriter(sender)
		return nil, false, err
	}
	if c, ok := sender.(interface{ Close() error }); ok {
		i.closeSend = gate.finish
		i.closeWriter = c.Close
	}
	return path, true, nil
}

// releaseSend finishes an in-flight Submit and closes a writer this instance
// opened. Start calls it when registration fails before the receive loop runs.
func (i *instance) releaseSend() {
	if i.closeSend != nil {
		_ = i.closeSend(context.Background())
		i.closeSend = nil
	}
	if i.closeWriter != nil {
		_ = i.closeWriter()
		i.closeWriter = nil
	}
}

// submitGate counts submissions on a writer this instance owns. Stop finishes
// the ones already inside Submit before it closes that writer.
type submitGate struct {
	inner periodic.Sender
	mu    sync.Mutex
	live  sync.WaitGroup
	shut  bool
}

func (g *submitGate) Submit(frame canbus.Frame) (periodic.Submission, error) {
	g.mu.Lock()
	if g.shut {
		g.mu.Unlock()
		return periodic.Submission{}, periodic.ErrSuperseded
	}
	g.live.Add(1)
	g.mu.Unlock()
	defer g.live.Done()
	return g.inner.Submit(frame)
}

// finish refuses later Submit calls and waits for one already inside Submit.
// A cancelled context leaves that call running and returns without closing
// over it. A Submit that finishes as the deadline expires is waited out.
func (g *submitGate) finish(ctx context.Context) error {
	g.mu.Lock()
	g.shut = true
	g.mu.Unlock()
	finished := make(chan struct{})
	go func() {
		g.live.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		select {
		case <-finished:
			return nil
		default:
			return ctx.Err()
		}
	}
}

func releaseWriter(sender periodic.Sender) {
	if c, ok := sender.(interface{ Close() error }); ok {
		_ = c.Close()
	}
}

// registerSession installs the session namespace before the receive loop
// starts. A nil session, and a session with no native registry, keep the
// caller's own registration.
func (i *instance) registerSession(session semdriver.Session) error {
	if session == nil {
		return nil
	}
	native := session.Native()
	if native == nil {
		return nil
	}
	return i.registerNamespace(native)
}

func (i *instance) run(ctx context.Context, recv receiver.Receiver, decode decoder, done chan struct{}) {
	defer close(done)
	for {
		record, err := recv.Receive(ctx)
		if err != nil {
			if ctx.Err() == nil {
				i.mu.Lock()
				i.err = err
				i.mu.Unlock()
			}
			return
		}
		frame, ferr := canbus.DecodeSocketCANRecord(record.Raw)
		i.mu.Lock()
		if i.fenced {
			i.mu.Unlock()
			continue
		}
		if ferr != nil {
			i.skipped++
			i.mu.Unlock()
			continue
		}
		evidence := canbusreg.Evidence{Frame: frame, Interface: record.Interface, Sequence: record.Sequence, Monotonic: record.Monotonic}
		copy(evidence.RawRecord[:], record.Raw)
		i.received++
		if out, ok := decode(evidence); ok {
			i.latest = out
		}
		session := i.session
		i.mu.Unlock()
		admitted := i.greeReceiveAdmitted(evidence)
		if admitted {
			i.retainGree(evidence)
			i.offerGreeReports(evidence)
		}
		i.observeNamespace(evidence)
		if admitted {
			i.publishReceived(ctx, session, evidence)
		}
	}
}

// FenceWithdrawal stops further decoding without blocking or calling back.
func (i *instance) FenceWithdrawal() {
	i.mu.Lock()
	i.fenced = true
	i.mu.Unlock()
}

// Stop ends the receive loop, closes the interface and reports the close.
// A call before Start records nothing, so Start can still open the receiver
// and the following Stop closes it. Registration that attached a namespace
// and then failed leaves that book here, because Start returned before
// started was set. The call that owns shutdown does not confirm while
// Submit is in flight or before the receive loop exits. A deadline that
// expires first returns an unconfirmed report, and the close finishes when
// that Submit or the receive loop ends without another Stop. A finished
// close is what every later Stop returns.
func (i *instance) Stop(ctx context.Context) semdriver.CloseReport {
	for {
		i.mu.Lock()
		if i.stopSettled {
			report := i.stopReport
			i.mu.Unlock()
			return report
		}
		if !i.started && i.stopWait == nil {
			i.mu.Unlock()
			namespaceBooks.Delete(i)
			return semdriver.CloseReport{Confirmed: true}
		}
		if i.stopWait == nil {
			return i.leadStopLocked(ctx)
		}
		wait := i.stopWait
		i.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return semdriver.CloseReport{Err: ctx.Err()}
		}
	}
}

// leadStopLocked owns i.mu. It runs one shutdown attempt and wakes every Stop
// that waited for it. The attempt is settled only when the close finished.
// A deadline returns the unconfirmed report and leaves the attempt running.
func (i *instance) leadStopLocked(ctx context.Context) semdriver.CloseReport {
	wait := make(chan struct{})
	i.stopWait = wait
	i.stopping = true
	i.mu.Unlock()
	report, settled := i.drainStop(ctx)
	if settled {
		i.settleStop(wait, report)
		return report
	}
	namespaceBooks.Delete(i)
	greeHolds.Delete(i)
	go i.continueStop(wait)
	return report
}

// continueStop finishes a close whose deadline expired. The instance is
// dropped after that unconfirmed report, so the receiver still closes when
// Submit or the receive loop ends.
func (i *instance) continueStop(wait chan struct{}) {
	report, settled := i.drainStop(context.Background())
	if !settled {
		i.mu.Lock()
		if i.stopWait == wait {
			i.stopWait = nil
		}
		i.mu.Unlock()
		close(wait)
		return
	}
	i.settleStop(wait, report)
}

func (i *instance) settleStop(wait chan struct{}, report semdriver.CloseReport) {
	namespaceBooks.Delete(i)
	greeHolds.Delete(i)
	i.mu.Lock()
	i.stopSettled = true
	i.stopReport = report
	i.stopWait = nil
	i.mu.Unlock()
	close(wait)
}

// drainStop stops publication, waits for an in-flight Submit, closes the
// receiver and waits for the receive loop. A Gree receiver that is also the
// sender is closed before that wait, because its Submit returns only after
// Close. PCS and LINK still wait, then close. A deadline that expires while
// Submit or the loop is still running returns an unconfirmed report and
// leaves the remaining work for continueStop. A writer Close error is
// finished work: it is kept, including when it matches the expired deadline,
// and Close runs once.
func (i *instance) drainStop(ctx context.Context) (semdriver.CloseReport, bool) {
	i.mu.Lock()
	path, owns, closeSend, closeWriter := i.send, i.ownsSend, i.closeSend, i.closeWriter
	// The borrowed receiver has no closeWriter. Waiting for its Submit before
	// Close never reaches Close when Submit itself blocks on Close.
	greeReceiver := i.config.Options.Profile == ProfileGree && closeSend != nil && closeWriter == nil
	if owns {
		i.send, i.ownsSend = nil, false
	}
	i.mu.Unlock()
	if owns && path != nil {
		path.Stop()
	}
	if greeReceiver {
		i.closeOpenedReceiver()
	}
	if closeSend != nil {
		err := closeSend(ctx)
		if err != nil && errors.Is(err, ctx.Err()) {
			// Submit is still inside the writer. Fence before Stop returns so
			// a later owned frame is not published. PCS and LINK leave the
			// receiver open until that Submit returns.
			i.fencePublication()
			return semdriver.CloseReport{Err: err}, false
		}
		i.noteStopErr(err)
		i.mu.Lock()
		i.closeSend = nil
		i.mu.Unlock()
	}
	i.mu.Lock()
	closeWriter = i.closeWriter
	i.closeWriter = nil
	i.mu.Unlock()
	if closeWriter != nil {
		i.noteStopErr(closeWriter())
	}
	i.mu.Lock()
	recv, cancel, done := i.recv, i.cancel, i.done
	i.mu.Unlock()
	if recv != nil {
		if cancel != nil {
			cancel()
		}
		i.noteStopErr(recv.Close())
		i.mu.Lock()
		i.recv, i.cancel = nil, nil
		i.mu.Unlock()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			select {
			case <-done:
			default:
				i.mu.Lock()
				err := errors.Join(i.stopErr, ctx.Err())
				i.mu.Unlock()
				return semdriver.CloseReport{Err: err}, false
			}
		}
		i.mu.Lock()
		i.done = nil
		i.mu.Unlock()
	}
	i.mu.Lock()
	err := i.stopErr
	i.mu.Unlock()
	return semdriver.CloseReport{Confirmed: err == nil, Err: err}, true
}

// closeOpenedReceiver closes the receiver this instance opened and drops the
// handle so a later step does not close it again. Cancel unblocks a receive
// that does not wake on Close.
func (i *instance) closeOpenedReceiver() {
	i.mu.Lock()
	recv, cancel := i.recv, i.cancel
	i.recv, i.cancel = nil, nil
	i.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if recv != nil {
		i.noteStopErr(recv.Close())
	}
}

func (i *instance) noteStopErr(err error) {
	if err == nil {
		return
	}
	i.mu.Lock()
	i.stopErr = errors.Join(i.stopErr, err)
	i.mu.Unlock()
}

// fencePublication stops further publication when Stop returns before Submit
// does. Cancelling the receive context ends the loop. The receiver stays open
// until that Submit returns.
func (i *instance) fencePublication() {
	i.mu.Lock()
	i.fenced = true
	cancel := i.cancel
	i.cancel = nil
	i.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (b *nsBook) invoke(ctx context.Context, name string, arg []byte) ([]byte, error) {
	closed, _, _, withdrawn := b.inst.namespaceState()
	if closed {
		return nil, errNamespaceStopped
	}
	if withdrawn {
		return nil, errInstanceWithdrawn
	}
	b.inst.mu.Lock()
	path := b.inst.send
	b.inst.mu.Unlock()
	if path != nil {
		if out, err, handled := path.invokeNamed(ctx, name, arg); handled {
			return out, err
		}
	}
	if namespaceInvoke == nil {
		return nil, errNamespaceUnbound
	}
	return namespaceInvoke(b.inst.key, name, arg)
}

// invokeNamed dispatches one native PCS or LINK command row. handled is false
// when the name is not a command of this path, so another profile keeps the
// caller seam.
func (p *Path) invokeNamed(ctx context.Context, name string, raw []byte) ([]byte, error, bool) {
	if p == nil {
		return nil, nil, false
	}
	switch p.config.Options.Profile {
	case ProfilePCS:
		for _, row := range pcs.Commands() {
			if row.ID != name {
				continue
			}
			kind := kindPCSClock
			if row.Identifier == 0x6F0 {
				kind = kindPCSDiscovery
			}
			out, err := p.dispatch(ctx, kind, row.Identifier, raw)
			return out, err, true
		}
		for _, row := range pcs.ExtendedCommands() {
			if row.ID != name {
				continue
			}
			if _, ok := p.extendedContract(); !ok {
				return nil, errExtendedSelection, true
			}
			out, err := p.dispatch(ctx, kindPCSExtended, row.Identifier, raw)
			return out, err, true
		}
	case ProfileLINK:
		for _, row := range link.Commands() {
			if row.ID != name {
				continue
			}
			out, err := p.dispatch(ctx, kindLINKClock, row, raw)
			return out, err, true
		}
	case ProfileGree:
		return p.invokeGreeNamed(ctx, name, raw)
	}
	return nil, nil, false
}

// extendedContract admits the extended time method of a resolved
// pcs-extended19 selection whose route is set. Flavor alone is not that
// selection. A release the selection leaves unknown, including QAAA/0011,
// has an empty group and admits no extended command. A selection without
// its route admits none. Source zero and destination zero are unassigned:
// the extended decoder rejects every frame on either, and the clock command
// submits nothing. The registered admission is that time method only.
func (p *Path) extendedContract() (pcs.ExtendedContract, bool) {
	if p == nil || p.config.Options.PCS == nil || p.config.Options.PCS.Flavor != "pcs-extended19" || !p.config.Options.PCS.RouteSet || p.config.Options.PCS.Source == 0 || p.config.Options.PCS.Destination == 0 {
		return "", false
	}
	id, err := p.config.receiverIdentity()
	if err != nil {
		return "", false
	}
	sel, err := NewPCSSelection(id, *p.config.Options.PCS)
	if err != nil || sel.SelectionGroup() == "" {
		return "", false
	}
	return pcs.ContractLegacyExtended19, true
}

// rawDocumentWindow is the most admitted records an instance retains. The
// bound is the unread-history limit; it is not a protocol limit. Eight is
// above the six records the existing readers assert.
const rawDocumentWindow = 8

// retainRaw keeps at most rawDocumentWindow documents. Once that window is
// full, the oldest document is dropped in place so the backing array does
// not grow with the stream.
func retainRaw(docs []nsRaw, doc nsRaw) []nsRaw {
	if len(docs) < rawDocumentWindow {
		return append(docs, doc)
	}
	copy(docs, docs[1:])
	docs[len(docs)-1] = doc
	return docs
}

// admitRaw stores one admitted document. PCS and LINK keep the opened
// interface's records inside rawDocumentWindow. A record whose name or index
// differs is not evidence of that instance and does not enter the window.
// Every other profile keeps the admitted history in full.
func (i *instance) admitRaw(docs []nsRaw, e canbusreg.Evidence) []nsRaw {
	profile := i.config.Options.Profile
	if profile == ProfilePCS || profile == ProfileLINK {
		if !i.ownsRecord(e) {
			return docs
		}
		return retainRaw(docs, rawDocument(e, false))
	}
	return append(docs, rawDocument(e, profile == ProfileCommon))
}

// rawDocumentsBound reports whether this instance registered raw.documents.
func (i *instance) rawDocumentsBound() bool {
	v, ok := namespaceBooks.Load(i)
	if !ok {
		return false
	}
	b := v.(*nsBook)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bound["raw.documents"]
}

// keepKnown retains a field's last value and receipt when the new evaluation
// is rejected. The failed observation's validity replaces the stored one.
func keepKnown(prev, next nsRow, rejected bool) nsRow {
	if !rejected || prev.value == nil {
		return next
	}
	next.value = prev.value
	next.received = prev.received
	if next.unit == "" {
		next.unit = prev.unit
	}
	return next
}
