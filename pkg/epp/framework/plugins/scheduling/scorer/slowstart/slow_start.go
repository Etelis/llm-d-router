package slowstart

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"

	logutil "github.com/llm-d/llm-d-router/pkg/common/observability/logging"
	"github.com/llm-d/llm-d-router/pkg/epp/framework/interface/plugin"
	"github.com/llm-d/llm-d-router/pkg/epp/framework/interface/scheduling"
)

const (
	// SlowStartScorerType is the type of the SlowStart scorer.
	SlowStartScorerType = "slow-start-scorer"

	defaultSlowStartWindow = 60 * time.Second
)

// Parameters defines the parameters for the SlowStart scorer.
type Parameters struct {
	// SlowStartWindow is the duration after a pod becomes Ready during
	// which its score ramps linearly from MinScore to 1.0, as a Go
	// duration string (e.g. "60s", "2m").
	// Default: 60s.
	SlowStartWindow string `json:"slowStartWindow,omitempty"`

	// MinScore is the score assigned to a pod at the instant it becomes
	// Ready. Range: 0.0 to 1.0.
	// Default: 0.0.
	MinScore float64 `json:"minScore,omitempty"`
}

// endpointScores implements logr.Marshaler to lazily convert endpoint keys
// to strings only when the log line is actually written.
type endpointScores map[scheduling.Endpoint]float64

func (s endpointScores) MarshalLog() interface{} {
	result := make(map[string]float64, len(s))
	for ep, score := range s {
		result[ep.GetMetadata().ID.String()] = score
	}
	return result
}

// compile-time type assertion
var _ scheduling.Scorer = &SlowStart{}

// Factory defines the factory function for the SlowStart scorer.
func Factory(name string, rawParameters *json.Decoder, handle plugin.Handle) (plugin.Plugin, error) {
	parameters := Parameters{}
	if rawParameters != nil {
		if err := rawParameters.Decode(&parameters); err != nil {
			return nil, fmt.Errorf("failed to parse the parameters of the '%s' scorer - %w", SlowStartScorerType, err)
		}
	}

	scorer, err := NewSlowStart(handle.Context(), &parameters)
	if err != nil {
		return nil, err
	}
	return scorer.WithName(name), nil
}

// NewSlowStart creates a new SlowStart scorer.
func NewSlowStart(ctx context.Context, params *Parameters) (*SlowStart, error) {
	logger := log.FromContext(ctx)

	window := defaultSlowStartWindow
	if params != nil && params.SlowStartWindow != "" {
		parsed, err := time.ParseDuration(params.SlowStartWindow)
		if err != nil {
			return nil, fmt.Errorf("invalid slowStartWindow for the '%s' scorer - %w", SlowStartScorerType, err)
		}
		if parsed <= 0 {
			return nil, fmt.Errorf("slowStartWindow for the '%s' scorer must be positive, got %s", SlowStartScorerType, parsed)
		}
		window = parsed
	}

	minScore := 0.0
	if params != nil && params.MinScore != 0 {
		if params.MinScore > 0 && params.MinScore <= 1.0 {
			minScore = params.MinScore
		} else {
			logger.Info("Ignoring out-of-range minScore; using default 0.0", "provided", params.MinScore)
		}
	}

	return &SlowStart{
		typedName: plugin.TypedName{Type: SlowStartScorerType},
		window:    window,
		minScore:  minScore,
		now:       time.Now,
	}, nil
}

// SlowStart penalizes endpoints whose pod recently became Ready so their
// share of traffic ramps up over a configurable window instead of arriving
// all at once. It counteracts the load scorers' preference for empty pods,
// which otherwise herds every concurrent request onto a just-recovered
// endpoint. It only reranks: a sole surviving candidate is still picked, so
// slow-start never blackholes traffic, and during a full rollout all
// penalties are equal so relative ranking is unchanged.
type SlowStart struct {
	typedName plugin.TypedName

	// window is the ramp duration after a pod becomes Ready.
	window time.Duration
	// minScore is the score at the moment a pod becomes Ready.
	minScore float64
	// now returns the current time; injectable for tests.
	now func() time.Time
}

// TypedName returns the typed name of the plugin.
func (s *SlowStart) TypedName() plugin.TypedName {
	return s.typedName
}

// WithName sets the name of the plugin.
func (s *SlowStart) WithName(name string) *SlowStart {
	s.typedName.Name = name
	return s
}

// Category returns the preference the scorer applies when scoring candidate endpoints.
func (s *SlowStart) Category() scheduling.ScorerCategory {
	return scheduling.Distribution
}

// Score scores endpoints by time since their pod became Ready: endpoints
// inside the slow-start window ramp linearly from minScore to 1.0, endpoints
// older than the window (or without readiness information) score 1.0.
func (s *SlowStart) Score(ctx context.Context, _ *scheduling.InferenceRequest,
	endpoints []scheduling.Endpoint) map[scheduling.Endpoint]float64 {
	now := s.now()

	scoredEndpointsMap := make(map[scheduling.Endpoint]float64, len(endpoints))
	for _, endpoint := range endpoints {
		readySince := endpoint.GetMetadata().ReadySince
		if readySince.IsZero() {
			scoredEndpointsMap[endpoint] = 1.0
			continue
		}

		age := now.Sub(readySince)
		if age >= s.window {
			scoredEndpointsMap[endpoint] = 1.0
			continue
		}
		if age < 0 {
			age = 0
		}
		scoredEndpointsMap[endpoint] = s.minScore + (1-s.minScore)*(float64(age)/float64(s.window))
	}

	log.FromContext(ctx).V(logutil.TRACE).Info("Scored endpoints", "scores", endpointScores(scoredEndpointsMap))
	return scoredEndpointsMap
}
