package slowstart

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8stypes "k8s.io/apimachinery/pkg/types"

	"github.com/llm-d/llm-d-router/pkg/epp/framework/interface/datalayer"
	"github.com/llm-d/llm-d-router/pkg/epp/framework/interface/scheduling"
	testutils "github.com/llm-d/llm-d-router/test/utils"
)

type stubEndpoint struct {
	metadata *datalayer.EndpointMetadata
	attr     datalayer.AttributeMap
}

func newTestEndpoint(name string, readySince time.Time) scheduling.Endpoint {
	return &stubEndpoint{
		metadata: &datalayer.EndpointMetadata{
			ID:         k8stypes.NamespacedName{Name: name, Namespace: "default"},
			ReadySince: readySince,
		},
		attr: datalayer.NewAttributes(),
	}
}

func (f *stubEndpoint) GetMetadata() *datalayer.EndpointMetadata   { return f.metadata }
func (f *stubEndpoint) UpdateMetadata(*datalayer.EndpointMetadata) {}
func (f *stubEndpoint) GetMetrics() *datalayer.Metrics             { return nil }
func (f *stubEndpoint) UpdateMetrics(*datalayer.Metrics)           {}
func (f *stubEndpoint) GetAttributes() datalayer.AttributeMap      { return f.attr }
func (f *stubEndpoint) String() string                             { return f.metadata.ID.String() }
func (f *stubEndpoint) Put(key string, val datalayer.Cloneable)    { f.attr.Put(key, val) }
func (f *stubEndpoint) Get(key string) (datalayer.Cloneable, bool) {
	return f.attr.Get(key)
}
func (f *stubEndpoint) Keys() []string                { return f.attr.Keys() }
func (f *stubEndpoint) Clone() datalayer.AttributeMap { return f.attr.Clone() }

func newTestScorer(t *testing.T, params *Parameters, now time.Time) *SlowStart {
	t.Helper()

	scorer, err := NewSlowStart(testutils.NewTestContext(t), params)
	require.NoError(t, err)
	scorer.now = func() time.Time { return now }
	return scorer
}

// TestSlowStartScorer_Score asserts the ramp contract: a pod that just became
// Ready scores minScore, decays linearly toward 1.0 as ReadySince ages, and
// pods outside the window or without readiness information score 1.0.
func TestSlowStartScorer_Score(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name       string
		params     *Parameters
		readySince []time.Time
		want       []float64
	}{
		{
			name:       "no readiness information scores neutral",
			params:     nil,
			readySince: []time.Time{{}, {}},
			want:       []float64{1.0, 1.0},
		},
		{
			name:   "ramp inside default 60s window",
			params: nil,
			readySince: []time.Time{
				now,                        // age 0
				now.Add(-15 * time.Second), // age 15s
				now.Add(-45 * time.Second), // age 45s
				now.Add(-60 * time.Second), // age = window
				now.Add(-10 * time.Minute), // long established
			},
			want: []float64{0.0, 0.25, 0.75, 1.0, 1.0},
		},
		{
			name:   "custom window and minScore",
			params: &Parameters{SlowStartWindow: "30s", MinScore: 0.5},
			readySince: []time.Time{
				now,
				now.Add(-15 * time.Second),
				now.Add(-30 * time.Second),
			},
			want: []float64{0.5, 0.75, 1.0},
		},
		{
			name:       "future readiness timestamp clamps to minScore",
			params:     nil,
			readySince: []time.Time{now.Add(10 * time.Second)},
			want:       []float64{0.0},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			scorer := newTestScorer(t, test.params, now)
			endpoints := make([]scheduling.Endpoint, 0, len(test.readySince))
			for i, readySince := range test.readySince {
				endpoints = append(endpoints, newTestEndpoint(string(rune('a'+i)), readySince))
			}

			got := scorer.Score(testutils.NewTestContext(t), nil, endpoints)

			for i, endpoint := range endpoints {
				score, ok := got[endpoint]
				assert.True(t, ok, "expected score for endpoint %v", endpoint)
				assert.InDelta(t, test.want[i], score, 1e-9)
			}
		})
	}
}

// TestSlowStartScorer_RecoveredPodDecaysTowardEstablished guards the herd
// scenario: a just-recovered pod must rank below established pods and close
// the gap monotonically as its ReadySince ages.
func TestSlowStartScorer_RecoveredPodDecaysTowardEstablished(t *testing.T) {
	readyAt := time.Now()
	established := newTestEndpoint("established", time.Time{})
	recovered := newTestEndpoint("recovered", readyAt)

	previous := -1.0
	for _, age := range []time.Duration{0, 15 * time.Second, 30 * time.Second, 45 * time.Second, 90 * time.Second} {
		scorer := newTestScorer(t, nil, readyAt.Add(age))
		scores := scorer.Score(testutils.NewTestContext(t), nil, []scheduling.Endpoint{established, recovered})

		assert.Equal(t, 1.0, scores[established])
		if age < defaultSlowStartWindow {
			assert.Less(t, scores[recovered], 1.0, "pod inside window must score below established at age %s", age)
		} else {
			assert.Equal(t, 1.0, scores[recovered], "pod outside window must score neutral")
		}
		assert.Greater(t, scores[recovered], previous, "score must increase with age")
		previous = scores[recovered]
	}
}

func TestNewSlowStart_InvalidWindow(t *testing.T) {
	ctx := testutils.NewTestContext(t)

	_, err := NewSlowStart(ctx, &Parameters{SlowStartWindow: "not-a-duration"})
	assert.Error(t, err)

	_, err = NewSlowStart(ctx, &Parameters{SlowStartWindow: "-10s"})
	assert.Error(t, err)
}

func TestNewSlowStart_OutOfRangeMinScoreIgnored(t *testing.T) {
	scorer := newTestScorer(t, &Parameters{MinScore: 1.5}, time.Now())

	endpoint := newTestEndpoint("pod-a", time.Now())
	scores := scorer.Score(testutils.NewTestContext(t), nil, []scheduling.Endpoint{endpoint})
	assert.Equal(t, 0.0, scores[endpoint], "out-of-range minScore falls back to 0.0")
}

func TestSlowStartScorer_Category(t *testing.T) {
	scorer := newTestScorer(t, nil, time.Now())
	assert.Equal(t, scheduling.Distribution, scorer.Category())
}

func TestSlowStartScorer_TypedName(t *testing.T) {
	scorer := newTestScorer(t, nil, time.Now())
	assert.Equal(t, SlowStartScorerType, scorer.TypedName().Type)

	scorer = scorer.WithName("test-scorer")
	assert.Equal(t, "test-scorer", scorer.TypedName().Name)
}
