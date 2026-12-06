package llm

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	pkgerrors "github.com/pkg/errors"
)

// The pipeline's stages.
//
// They are the stages of the real runner in `src/pipeline/runner.ts`: Architect
// builds the foundation, Planner plans a chapter, Composer composes its brief,
// Writer drafts it, Settler folds its state changes in, Auditor reviews continuity
// and Reviser rewrites. Each may use a different model — planning benefits from a
// strong model, drafting from a long-window one — which is why routing is per stage
// rather than global.
const (
	StageArchitect = "architect"
	StagePlanner   = "planner"
	StageComposer  = "composer"
	StageWriter    = "writer"
	StageSettler   = "settler"
	StageAuditor   = "auditor"
	StageReviser   = "reviser"
)

// StageNames lists the stages in pipeline order.
var StageNames = []string{
	StageArchitect, StagePlanner, StageComposer, StageWriter,
	StageSettler, StageAuditor, StageReviser,
}

// ProviderConfig is one endpoint the router may talk to.
type ProviderConfig struct {
	// Name is the key a stage refers to.
	Name string
	// BaseURL is the API root.
	BaseURL string
	// APIKey is the bearer credential.
	APIKey string
	// RequestsPerMinute throttles this provider. Zero means unthrottled.
	RequestsPerMinute int
	// FailureThreshold is how many consecutive transient failures quarantine the
	// provider. Zero disables quarantine.
	FailureThreshold int
	// Cooldown is how long a quarantined provider is left alone.
	Cooldown time.Duration
	// HTTPClient is an optional shared transport (proxies, TLS settings).
	HTTPClient *http.Client
}

// StageConfig is what one stage calls.
type StageConfig struct {
	// Provider names a ProviderConfig.
	Provider string
	// Model is the model name.
	Model string
	// Stream turns on SSE streaming for this stage.
	Stream bool
	// Temperature and MaxTokens override the provider defaults.
	Temperature *float64
	MaxTokens   int
}

// Router resolves a stage to a configured Client.
//
// # Per-provider isolation
//
// A provider that keeps failing is QUARANTINED rather than retried by every stage
// that routes to it: a broken key or a throttled account would otherwise spend the
// whole pipeline's budget failing. Upstream keeps provider errors inside the
// client; here the gate is explicit, so one provider's trouble cannot stall
// another's work.
//
// A Router is safe for concurrent use.
type Router struct {
	mutex     sync.Mutex
	providers map[string]ProviderConfig
	stages    map[string]StageConfig
	fallback  StageConfig
	clients   map[string]Client
	gates     map[string]*providerGate
}

// NewRouter returns an empty router.
func NewRouter() *Router {
	return &Router{
		providers: make(map[string]ProviderConfig),
		stages:    make(map[string]StageConfig),
		clients:   make(map[string]Client),
		gates:     make(map[string]*providerGate),
	}
}

// RegisterProvider adds or replaces a provider.
func (r *Router) RegisterProvider(config ProviderConfig) error {
	if strings.TrimSpace(config.Name) == "" {
		return pkgerrors.New("inkos/llm: a provider needs a name")
	}
	if strings.TrimSpace(config.BaseURL) == "" {
		return pkgerrors.Errorf("inkos/llm: provider %q needs a base URL", config.Name)
	}

	r.mutex.Lock()
	defer r.mutex.Unlock()

	r.providers[config.Name] = config

	// A changed provider config invalidates its cached clients and its gate.
	for key := range r.clients {
		if strings.HasPrefix(key, config.Name+"|") {
			delete(r.clients, key)
		}
	}
	delete(r.gates, config.Name)

	return nil
}

// SetStage assigns a stage its model.
func (r *Router) SetStage(stage string, config StageConfig) error {
	if strings.TrimSpace(config.Provider) == "" {
		return pkgerrors.Errorf("inkos/llm: stage %q needs a provider", stage)
	}
	if strings.TrimSpace(config.Model) == "" {
		return pkgerrors.Errorf("inkos/llm: stage %q needs a model", stage)
	}

	r.mutex.Lock()
	defer r.mutex.Unlock()

	r.stages[stage] = config

	return nil
}

// SetFallback assigns what a stage without its own entry inherits.
func (r *Router) SetFallback(config StageConfig) {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	r.fallback = config
}

// Client returns the client for a stage.
//
// A stage without its own configuration uses the fallback, so a deployment may
// configure one model for everything and refine it stage by stage later.
func (r *Router) Client(stage string) (Client, error) {
	r.mutex.Lock()
	defer r.mutex.Unlock()

	config, ok := r.stages[stage]
	if !ok {
		config = r.fallback
	}
	if strings.TrimSpace(config.Provider) == "" || strings.TrimSpace(config.Model) == "" {
		return nil, pkgerrors.Errorf("inkos/llm: stage %q has no model configured", stage)
	}

	key := config.Provider + "|" + config.Model + "|" + boolKey(config.Stream)
	if cached, found := r.clients[key]; found {
		return cached, nil
	}

	provider, found := r.providers[config.Provider]
	if !found {
		return nil, pkgerrors.Errorf("inkos/llm: stage %q names an unknown provider %q", stage, config.Provider)
	}

	base, err := NewOpenAIClient(Config{
		Provider:    provider.Name,
		BaseURL:     provider.BaseURL,
		APIKey:      provider.APIKey,
		Model:       config.Model,
		Stream:      config.Stream,
		Temperature: config.Temperature,
		MaxTokens:   config.MaxTokens,
		HTTPClient:  provider.HTTPClient,
	})
	if err != nil {
		return nil, err
	}

	var client Client = base
	if gate := r.gateFor(provider); gate != nil {
		client = &gatedClient{inner: base, gate: gate, provider: provider.Name}
	}

	r.clients[key] = client

	return client, nil
}

// gateFor returns the provider's gate, creating it once.
func (r *Router) gateFor(provider ProviderConfig) *providerGate {
	if provider.RequestsPerMinute <= 0 && provider.FailureThreshold <= 0 {
		return nil
	}

	if existing, found := r.gates[provider.Name]; found {
		return existing
	}

	gate := newProviderGate(provider)
	r.gates[provider.Name] = gate

	return gate
}

// boolKey renders a bool for a cache key.
func boolKey(value bool) string {
	if value {
		return "stream"
	}
	return "buffered"
}

// providerGate throttles and quarantines one provider.
type providerGate struct {
	mutex             sync.Mutex
	requestsPerMinute int
	failureThreshold  int
	cooldown          time.Duration

	tokens     float64
	lastRefill time.Time

	consecutiveFailures int
	openUntil           time.Time
}

// newProviderGate builds a gate.
func newProviderGate(config ProviderConfig) *providerGate {
	return &providerGate{
		requestsPerMinute: config.RequestsPerMinute,
		failureThreshold:  config.FailureThreshold,
		cooldown:          config.Cooldown,
		tokens:            float64(config.RequestsPerMinute),
		lastRefill:        time.Now(),
	}
}

// allow reports whether a call may proceed.
func (g *providerGate) allow() error {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	if time.Now().Before(g.openUntil) {
		return pkgerrors.Errorf(
			"inkos/llm: the provider is quarantined until %s after repeated transient failures",
			g.openUntil.UTC().Format(time.RFC3339))
	}

	if g.requestsPerMinute <= 0 {
		return nil
	}

	now := time.Now()
	g.tokens += now.Sub(g.lastRefill).Minutes() * float64(g.requestsPerMinute)
	g.lastRefill = now

	if maximum := float64(g.requestsPerMinute); g.tokens > maximum {
		g.tokens = maximum
	}

	if g.tokens < 1 {
		return pkgerrors.New("inkos/llm: the provider's per-minute request budget is spent")
	}

	g.tokens--

	return nil
}

// record folds an outcome into the failure counter.
func (g *providerGate) record(err error) {
	if g.failureThreshold <= 0 {
		return
	}

	g.mutex.Lock()
	defer g.mutex.Unlock()

	if err == nil {
		g.consecutiveFailures = 0
		return
	}

	if !isTransient(err) {
		// A malformed request or a rejected key is not the provider being unhealthy;
		// quarantining for it would hide the real problem behind a cooldown.
		return
	}

	g.consecutiveFailures++
	if g.consecutiveFailures < g.failureThreshold {
		return
	}

	cooldown := g.cooldown
	if cooldown <= 0 {
		cooldown = time.Minute
	}
	g.openUntil = time.Now().Add(cooldown)
	g.consecutiveFailures = 0
}

// gatedClient applies a provider gate around a client.
type gatedClient struct {
	inner    Client
	gate     *providerGate
	provider string
}

// Provider implements Client.
func (g *gatedClient) Provider() string { return g.provider }

// Model implements Client.
func (g *gatedClient) Model() string { return g.inner.Model() }

// Chat implements Client.
func (g *gatedClient) Chat(
	ctx context.Context,
	messages []Message,
	options Options,
	progress ProgressFunc,
) (Response, error) {
	if err := g.gate.allow(); err != nil {
		return Response{}, err
	}

	response, err := g.inner.Chat(ctx, messages, options, progress)
	g.gate.record(err)

	return response, err
}
