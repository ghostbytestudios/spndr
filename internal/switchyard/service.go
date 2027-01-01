package switchyard

import (
	"context"
	"database/sql"
	"net/http"
	"sync"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/keystore"
	"github.com/ghostbytestudios/spndr/internal/store"
)

const (
	workers        = 4
	defaultApp     = "switchyard"
	originManual   = "manual"
	originSchedule = "schedule"
	originWebhook  = "webhook"
	originAPI      = "api"
	switchedOff    = "Switchyard is off. Turn it on in Settings."
)

var (
	scheduleEvery = 5 * time.Second
	sweepEvery    = time.Hour
	costDelay     = time.Second
)

type Tokens interface {
	Issue(appID, runID string) (token string)
	Revoke(token string)
}

type Deps struct {
	Home       string
	Port       func() int
	Store      *store.Store
	Keys       keystore.Store
	Pricing    func() *core.Pricing
	Config     func() core.Config
	SaveConfig func(change func(*core.Config)) error
	Tokens     Tokens
	Publish    func(event any)
	Log        func(level, message string)
	EnginePath string
}

type Service struct {
	deps    Deps
	db      *sql.DB
	engine  *engine
	control http.Handler
	public  http.Handler
	signal  *signals

	ctx  context.Context
	stop context.CancelFunc
	wake chan struct{}
	wait sync.WaitGroup

	mu      sync.Mutex
	started bool
	closing bool
	active  map[string]context.CancelFunc
}

func New(deps Deps) (*Service, error) {
	db, err := openDatabase(deps.Home)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &Service{
		deps:   deps,
		db:     db,
		engine: &engine{override: deps.EnginePath},
		signal: newSignals(),
		ctx:    ctx,
		stop:   stop,
		wake:   make(chan struct{}, 1),
		active: map[string]context.CancelFunc{},
	}
	s.control = s.controlRoutes()
	s.public = s.publicRoutes()
	return s, nil
}

func (s *Service) Control() http.Handler { return s.control }

func (s *Service) Public() http.Handler { return s.public }

func (s *Service) log(level, message string) {
	if s.deps.Log != nil {
		s.deps.Log(level, message)
	}
}

func (s *Service) publish(event any) {
	if s.deps.Publish != nil {
		s.deps.Publish(event)
	}
}

func (s *Service) enabled() bool { return s.deps.Config().Switchyard.Enabled }

func (s *Service) Start() {
	s.mu.Lock()
	if s.started || s.closing {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.wait.Add(2)
	s.mu.Unlock()
	if err := s.recoverRuns(); err != nil {
		s.log("error", "Switchyard could not recover its runs: "+err.Error())
	}
	go s.dispatch()
	go s.housekeeping()
	s.poke()
}

func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return nil
	}
	s.closing = true
	s.mu.Unlock()
	s.stop()
	finished := make(chan struct{})
	go func() {
		s.wait.Wait()
		close(finished)
	}()
	var err error
	select {
	case <-finished:
	case <-ctx.Done():
		err = ctx.Err()
	}
	if closeErr := s.db.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) background(work func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.wait.Add(1)
	go func() {
		defer s.wait.Done()
		work()
	}()
	return true
}

func (s *Service) dispatch() {
	defer s.wait.Done()
	slots := make(chan struct{}, workers)
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		}
		for s.enabled() && s.ctx.Err() == nil {
			select {
			case slots <- struct{}{}:
			case <-s.ctx.Done():
				return
			}
			id, err := s.claim()
			if err != nil {
				s.log("error", "Switchyard could not read its queue: "+err.Error())
			}
			if id == "" {
				<-slots
				break
			}
			if !s.background(func() {
				defer func() { <-slots }()
				s.process(id)
			}) {
				return
			}
		}
	}
}

func (s *Service) housekeeping() {
	defer s.wait.Done()
	schedules := time.NewTicker(scheduleEvery)
	sweeps := time.NewTicker(sweepEvery)
	defer schedules.Stop()
	defer sweeps.Stop()
	s.runSchedules(time.Now())
	s.sweep(time.Now())
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-schedules.C:
			s.runSchedules(now)
		case now := <-sweeps.C:
			s.sweep(now)
		}
	}
}

func (s *Service) sweep(now time.Time) {
	report := func(err error) {
		if err != nil && s.ctx.Err() == nil {
			s.log("error", "Switchyard could not remove old records: "+err.Error())
		}
	}
	if days := s.deps.Config().Switchyard.RetentionDays; days > 0 {
		_, err := s.db.Exec("DELETE FROM runs WHERE status IN ('succeeded', 'failed', 'cancelled') AND COALESCE(finished_at, created_at) < ?",
			core.ISO(now.AddDate(0, 0, -days)))
		report(err)
	}
	_, err := s.db.Exec("DELETE FROM webhook_deliveries WHERE received_at < ?", core.ISO(now.Add(-deliveryMemory)))
	report(err)
	_, err = s.db.Exec("DELETE FROM audit WHERE id <= (SELECT MAX(id) FROM audit) - 10000")
	report(err)
}

type signals struct {
	mu   sync.Mutex
	runs map[string]map[chan struct{}]struct{}
}

func newSignals() *signals { return &signals{runs: map[string]map[chan struct{}]struct{}{}} }

func (n *signals) listen(run string) (<-chan struct{}, func()) {
	channel := make(chan struct{}, 1)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.runs[run] == nil {
		n.runs[run] = map[chan struct{}]struct{}{}
	}
	n.runs[run][channel] = struct{}{}
	return channel, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		delete(n.runs[run], channel)
		if len(n.runs[run]) == 0 {
			delete(n.runs, run)
		}
	}
}

func (n *signals) send(run string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for channel := range n.runs[run] {
		select {
		case channel <- struct{}{}:
		default:
		}
	}
}
