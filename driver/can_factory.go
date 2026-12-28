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
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/catalog"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
	"github.com/Project-Helianthus/helianthus-canbusreg/driverdata/families"
)

// Kind is the driver kind of every instance this factory plans.
const Kind semdriver.DriverKind = "canbusreg"

const (
	transportProvider     = "helianthus-canbus"
	transportAccessDomain = "socketcan"
)

type openFunc func(string) (receiver.Receiver, error)

type interfaceOpenError struct{ error }

func (e interfaceOpenError) Unwrap() error { return e.error }

func (e interfaceOpenError) ConfigRejected() bool {
	return errors.Is(e.error, canbus.ErrUnsupportedPlatform)
}

func (e interfaceOpenError) Retryable() bool { return !e.ConfigRejected() }

// writeFunc opens the transport writer for a receiver without Submit.
type writeFunc func(string) (periodic.Sender, error)

// Factory is the SemReg driver factory of the CAN driver.
type Factory struct {
	mu            sync.Mutex
	storageMu     sync.Mutex
	planned       map[semdriver.InstanceKey]InstanceConfig
	open          openFunc
	write         writeFunc
	clock         Clock
	receiveOrigin time.Time
}

// A wall-only reference recovers the receiver's wall origin from its offset.
var transportReceiveOrigin = func() time.Time {
	now := time.Now().UTC()
	return now.Add(-receiver.MonotonicAt(now))
}()

// NewFactory returns the CAN driver factory. Instances open their interface
// through receiver.Open and use the transport writer for eligible send paths.
func NewFactory() *Factory {
	return &Factory{planned: map[semdriver.InstanceKey]InstanceConfig{}, open: receiver.Open, write: socketCANWriter}
}

func socketCANWriter(name string) (periodic.Sender, error) {
	return periodic.OpenSocketCAN(name, func() time.Duration { return receiver.MonotonicAt(time.Now()) })
}

func waitCadence(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

func (p *Path) runHeartbeat() {
	start := p.clock.Now()
	for p.cadence.Err() == nil {
		_ = p.PublishDue()
		delay := heartbeatPeriod - (p.clock.Now()-start)%heartbeatPeriod
		if err := p.clock.Wait(p.cadence, delay); err != nil {
			return
		}
	}
}

// Descriptor returns the families the factory declares.
func (f *Factory) Descriptor() semdriver.Descriptor {
	return semdriver.Descriptor{
		Families: []catalog.Family{
			families.GrowattLowVoltageBMS(),
			families.GrowattV108(),
			families.GrowattCommon(),
			families.GrowattMonitor(),
			families.GrowattPCS(),
			families.GrowattLINK(),
			families.GreeVRF(),
		},
		Kinds: []semdriver.DriverKind{Kind},
	}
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
		RetryPolicy: semdriver.RetryPolicy{
			Budget:       5,
			InitialDelay: time.Second,
			MaxDelay:     30 * time.Second,
			JitterRatio:  0.2,
			Persistent: semdriver.PersistentRetry{
				Enabled:      true,
				InitialDelay: time.Second,
				MaxDelay:     5 * time.Minute,
			},
		},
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
	return &instance{
		key: plan.Instance, config: config, open: f.open, write: f.write,
		clock: f.clock, receiveOrigin: f.receiveOrigin, storageMu: &f.storageMu,
	}, nil
}

type decoder func(canbusreg.Evidence) (any, bool)

type instance struct {
	key           semdriver.InstanceKey
	config        InstanceConfig
	open          openFunc
	write         writeFunc
	clock         Clock
	receiveOrigin time.Time

	// publishing is held over one publication: the receive loop and a repeated
	// owner withdrawal both publish. It guards sourcePublished and
	// ownersPublished, and is taken before mu.
	publishing sync.Mutex
	// Storage declarations on the same host can revise the same graph record.
	storageMu *sync.Mutex
	// A failed publication leaves the source declaration for the next batch.
	sourcePublished bool
	// The receive loop's alone: the revision of each candidate published
	// and not since withdrawn, and the V1.08 conditions the latest status
	// frames state.
	published map[semreg.CandidateID]semreg.Uint64
	// declared is each module and cell this session has declared or found
	// current; receive loop only.
	declared map[semreg.ResourceID]bool
	// ownersPublished is set once the host holds the storage system and battery
	// the options declare.
	ownersPublished bool
	conditions      bms.V108Conditions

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
	failure  chan struct{}
	// send is the path opened for a configured instance that can submit a
	// frame. ownsSend is set only for that path, so Stop leaves a path the
	// caller opened through OpenSend running. sendGate stops new submissions
	// and tracks in-flight ones. closeWriter releases a separate writer this
	// instance opened, once, after submissions drain.
	send        *Path
	ownsSend    bool
	sendGate    *submitGate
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
	// raw.documents is not registered. A registered PCS, LINK or Gree instance
	// keeps at most rawDocumentWindow records that belong to its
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
		return interfaceOpenError{fmt.Errorf("open %s: %w", i.config.Interface, err)}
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
	var native semdriver.NativeRegistry
	if session != nil {
		native = session.Native()
	}
	path, owns, err := i.openSend(identity, recv, native != nil)
	if err != nil {
		_ = recv.Close()
		return err
	}
	if native != nil {
		err = i.registerNamespace(native)
	}
	if err != nil {
		if owns {
			path.Stop()
		}
		i.releaseSend()
		_ = recv.Close()
		return err
	}
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	i.started, i.cancel, i.recv, i.done, i.session = true, cancel, recv, make(chan struct{}), session
	i.failure = make(chan struct{})
	i.bound = identity
	i.send, i.ownsSend, i.suppressRaw = path, owns, !i.rawDocumentsBound()
	if i.config.Options.Profile == ProfileGree {
		i.noteBridge(session)
		i.rebindGreePath(path)
	}
	go i.run(loopCtx, recv, decode, path, i.done)
	return nil
}

// TerminalFailure signals a terminal receive failure for this generation.
func (i *instance) TerminalFailure() <-chan struct{} {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.failure
}

// openSend uses the receiver's sender when available, otherwise the writer
// for the configured interface.
func (i *instance) openSend(identity canbus.InterfaceIdentity, recv receiver.Receiver, hasNativeMethods bool) (*Path, bool, error) {
	switch i.config.Options.Profile {
	case ProfileV104:
		if i.config.Options.V104Role != RoleInverter {
			return nil, false, nil
		}
	case ProfileV108:
		// V1.08 has only caller-driven native commands.
		if !hasNativeMethods {
			return nil, false, nil
		}
	case ProfilePCS, ProfileLINK, ProfileGree:
	default:
		return nil, false, nil
	}
	clock := i.clock
	if clock.Now == nil {
		clock.Now = func() time.Duration { return receiver.MonotonicAt(time.Now()) }
	}
	if clock.Wait == nil {
		clock.Wait = waitCadence
	}
	if sender, ok := recv.(periodic.Sender); ok {
		gate := &submitGate{inner: sender}
		path, err := NewPath(i.config, identity, gate, clock)
		if err != nil {
			return nil, false, err
		}
		i.sendGate = gate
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
	i.sendGate = gate
	if c, ok := sender.(interface{ Close() error }); ok {
		i.closeWriter = c.Close
	}
	return path, true, nil
}

// releaseSend finishes an in-flight Submit and closes a writer this instance
// opened. Start calls it when registration fails before the receive loop runs.
func (i *instance) releaseSend() {
	if i.sendGate != nil {
		<-i.sendGate.seal()
		i.sendGate = nil
	}
	if i.closeWriter != nil {
		_ = i.closeWriter()
		i.closeWriter = nil
	}
}

// submitGate counts submissions on a writer this instance owns. Stop finishes
// the ones already inside Submit before it closes that writer.
type submitGate struct {
	inner   periodic.Sender
	mu      sync.Mutex
	live    sync.WaitGroup
	drained chan struct{}
}

func (g *submitGate) Submit(frame canbus.Frame) (periodic.Submission, error) {
	g.mu.Lock()
	if g.drained != nil {
		g.mu.Unlock()
		return periodic.Submission{}, periodic.ErrSuperseded
	}
	g.live.Add(1)
	g.mu.Unlock()
	defer g.live.Done()
	return g.inner.Submit(frame)
}

// seal refuses later Submit calls and signals when in-flight calls finish.
func (g *submitGate) seal() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.drained == nil {
		g.drained = make(chan struct{})
		go func() {
			g.live.Wait()
			close(g.drained)
		}()
	}
	return g.drained
}

func releaseWriter(sender periodic.Sender) {
	if c, ok := sender.(interface{ Close() error }); ok {
		_ = c.Close()
	}
}

func (i *instance) run(ctx context.Context, recv receiver.Receiver, decode decoder, path *Path, done chan struct{}) {
	defer close(done)
	if path != nil && i.config.Options.Profile == ProfileV104 {
		heartbeatDone := make(chan struct{})
		go func() {
			defer close(heartbeatDone)
			path.runHeartbeat()
		}()
		defer func() {
			path.cancelCadence()
			<-heartbeatDone
		}()
	}
	i.mu.Lock()
	session := i.session
	i.mu.Unlock()
	defer i.startOwnerWithdrawal(ctx, session)()
	for {
		record, err := recv.Receive(ctx)
		if err != nil {
			i.mu.Lock()
			if !i.stopping && !i.fenced && !errors.Is(err, context.Canceled) {
				i.fenceLowVoltageSendLocked()
				close(i.failure)
			}
			i.mu.Unlock()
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
		i.received++
		if record.Interface != i.bound {
			i.mu.Unlock()
			continue
		}
		evidence := canbusreg.Evidence{Frame: frame, Interface: record.Interface, Sequence: record.Sequence, Monotonic: record.Monotonic}
		copy(evidence.RawRecord[:], record.Raw)
		if out, ok := decode(evidence); ok {
			i.latest = out
		}
		i.mu.Unlock()
		if path != nil && i.config.Options.Profile == ProfileV108 && evidence.Interface == path.identity {
			switch frame.ID().Value() {
			case 0x324, 0x325:
				path.OfferFrame(frame)
			}
		}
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
	i.fenceLowVoltageSendLocked()
	i.mu.Unlock()
}

func (i *instance) fenceLowVoltageSendLocked() {
	if i.sendGate != nil && i.send != nil && (i.config.Options.Profile == ProfileV104 || i.config.Options.Profile == ProfileV108) {
		i.sendGate.seal()
		i.send.Stop()
	}
}

// Stop ends the receive loop, closes the interface and reports the close.
// A call before Start records nothing, so Start can still open the receiver
// and the following Stop closes it. Registration that attached a namespace
// and then failed leaves that book here, because Start returned before
// started was set. The call that owns shutdown does not confirm while
// Submit is in flight or before the receive loop exits. A deadline that
// expires first returns an unconfirmed report. Shutdown then closes the
// receiver before waiting for Submit and the receive loop to finish. With
// no deadline, Stop closes a receiver that supplies the sender before
// waiting for Submit. A finished close is what every later Stop returns.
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
	i.fenceLowVoltageSendLocked()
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

// continueStop closes the receiver before waiting without a deadline.
// The receiver's Close can be what lets the in-flight Submit return.
func (i *instance) continueStop(wait chan struct{}) {
	i.fencePublication()
	i.closeOpenedReceiver()
	report, _ := i.drainStop(context.Background())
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

// drainStop stops the owned send path and drains in-flight submissions.
// A deadline during the drain or receive wait leaves the remaining work for
// continueStop. A writer Close error is retained even when it matches the
// expired deadline.
func (i *instance) drainStop(ctx context.Context) (semdriver.CloseReport, bool) {
	i.mu.Lock()
	path, owns, sendGate := i.send, i.ownsSend, i.sendGate
	_, receiverSends := i.recv.(periodic.Sender)
	if owns {
		i.send, i.ownsSend = nil, false
	}
	i.mu.Unlock()
	if owns && path != nil {
		path.Stop()
	}
	if sendGate != nil {
		drained := sendGate.seal()
		if _, hasDeadline := ctx.Deadline(); !hasDeadline && receiverSends {
			// Close can unblock a Submit on this receiver.
			i.fencePublication()
			i.closeOpenedReceiver()
		}
		select {
		case <-drained:
		case <-ctx.Done():
			select {
			case <-drained:
			default:
				i.fencePublication()
				return semdriver.CloseReport{Err: ctx.Err()}, false
			}
		}
		i.mu.Lock()
		i.sendGate = nil
		i.mu.Unlock()
	}
	i.mu.Lock()
	closeWriter := i.closeWriter
	i.closeWriter = nil
	i.mu.Unlock()
	if closeWriter != nil {
		i.noteStopErr(closeWriter())
	}
	i.closeOpenedReceiver()
	i.mu.Lock()
	done := i.done
	i.mu.Unlock()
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

// fencePublication stops further publication and cancels the receive context.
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

// invokeNamed dispatches one native command row. handled is false
// when the name is not a command of this path, so another profile keeps the
// caller seam.
func (p *Path) invokeNamed(ctx context.Context, name string, raw []byte) ([]byte, error, bool) {
	if p == nil {
		return nil, nil, false
	}
	switch p.config.Options.Profile {
	case ProfileV108:
		for _, method := range v108Methods {
			if method.local == name {
				out, err := p.dispatch(ctx, method.kind, nil, raw)
				return out, err, true
			}
		}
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
// pcs-extended19 selection whose route DecodePCSExtended accepts as a
// write route. Flavor alone is not that selection. A release the selection
// leaves unknown, including QAAA/0011, has an empty group and admits no
// extended command. A selection without its route admits none. A route the
// decoder rejects for every frame admits none. A raw-only gateway record
// is not that route, and the clock submits nothing. The registered
// admission is that time method only.
func (p *Path) extendedContract() (pcs.ExtendedContract, bool) {
	if p == nil || p.config.Options.PCS == nil || p.config.Options.PCS.Flavor != "pcs-extended19" || !p.config.Options.PCS.RouteSet {
		return "", false
	}
	id, err := p.config.receiverIdentity()
	if err != nil {
		return "", false
	}
	sel, err := NewPCSSelection(id, *p.config.Options.PCS)
	if err != nil || sel.SelectionGroup() == "" || !extendedRouteDecodes(sel) {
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

// admitRaw stores one admitted document. PCS, LINK and Gree use rawDocumentWindow.
// PCS and LINK require the configured interface identity. Gree's interface
// admission happens in observeNamespace. Other profiles keep the admitted
// history in full.
func (i *instance) admitRaw(docs []nsRaw, e canbusreg.Evidence) []nsRaw {
	profile := i.config.Options.Profile
	if profile == ProfilePCS || profile == ProfileLINK || profile == ProfileGree {
		if profile != ProfileGree && !i.ownsRecord(e) {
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
	next.name = prev.name
	next.received = prev.received
	if next.unit == "" {
		next.unit = prev.unit
	}
	return next
}
