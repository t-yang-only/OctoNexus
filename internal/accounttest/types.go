package accounttest

// FingerprintStatus describes the locally available Dubias reference bank.
type FingerprintStatus struct {
	Ready          bool   `json:"ready"`
	DetectorSHA256 string `json:"detector_sha256,omitempty"`
	BuiltAt        string `json:"built_at,omitempty"`
	ModelCount     int    `json:"model_count,omitempty"`
	SampleCount    int    `json:"sample_count,omitempty"`
	LastCheckedAt  int64  `json:"last_checked_at,omitempty"`
	Stale          bool   `json:"stale"`
	SourceURL      string `json:"source_url"`
	Error          string `json:"error,omitempty"`
}

// AccountTarget is one channel-key-model grant that can be tested.
type AccountTarget struct {
	ChannelID   int    `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	KeyName     string `json:"key_name"`
	Model       string `json:"model"`
	Protocols   uint8  `json:"protocols"`
	Available   bool   `json:"available"`
}

// TargetList is the account target catalog for the test setup form.
type TargetList struct {
	Accounts []AccountTarget `json:"accounts"`
	Models   []string        `json:"models"`
}

// FingerprintRunRequest starts one three-round Dubias fingerprint test against a saved channel key.
type FingerprintRunRequest struct {
	BatchID   string `json:"batch_id"`
	ChannelID int    `json:"channel_id" binding:"required"`
	KeyName   string `json:"key_name"`
	Model     string `json:"model" binding:"required"`
	Protocol  uint8  `json:"protocol"`
	Effort    string `json:"effort"`
}

// FingerprintCandidate is one ranked model candidate.
type FingerprintCandidate struct {
	ModelID     string   `json:"model_id"`
	Name        string   `json:"name"`
	Family      string   `json:"family"`
	Score       float64  `json:"score"`
	Probability *float64 `json:"probability"`
}

// FingerprintSample is one challenge and the decoded reply summary.
type FingerprintSample struct {
	Index           int      `json:"index"`
	Status          string   `json:"status"`
	ExpectedCount   int      `json:"expected_count"`
	AcceptedCount   int      `json:"accepted_count"`
	Lang            string   `json:"lang,omitempty"`
	Prompt          string   `json:"prompt,omitempty"`
	RawReply        string   `json:"raw_reply,omitempty"`
	Text            string   `json:"text,omitempty"`
	ResponseModel   string   `json:"response_model,omitempty"`
	ResponseID      string   `json:"response_id,omitempty"`
	TTFTMS          *int64   `json:"ttft_ms,omitempty"`
	TokensPerSecond *float64 `json:"tokens_per_second,omitempty"`
	SpeedEstimated  bool     `json:"speed_estimated,omitempty"`
	Error           string   `json:"error,omitempty"`
}

// FingerprintResult is the analysis and telemetry of one channel-key test.
type FingerprintResult struct {
	ID                      string                 `json:"id"`
	BatchID                 string                 `json:"batch_id"`
	ChannelID               int                    `json:"channel_id"`
	ChannelName             string                 `json:"channel_name"`
	KeyName                 string                 `json:"key_name"`
	Model                   string                 `json:"model"`
	Protocol                uint8                  `json:"protocol"`
	Effort                  string                 `json:"effort,omitempty"`
	Status                  string                 `json:"status"`
	StartedAt               string                 `json:"started_at"`
	FinishedAt              string                 `json:"finished_at"`
	DurationMS              int64                  `json:"duration_ms"`
	Decision                string                 `json:"decision,omitempty"`
	MatchVerdict            string                 `json:"match_verdict,omitempty"`
	PredictionID            string                 `json:"prediction_id,omitempty"`
	PredictionName          string                 `json:"prediction_name,omitempty"`
	FamilyPrediction        string                 `json:"family_prediction,omitempty"`
	FamilyPredictionName    string                 `json:"family_prediction_name,omitempty"`
	Probability             *float64               `json:"probability,omitempty"`
	ProbabilityStatus       string                 `json:"probability_status,omitempty"`
	Candidates              []FingerprintCandidate `json:"candidates"`
	ResponseModels          []string               `json:"response_models"`
	UsedOutputs             int                    `json:"used_outputs"`
	Samples                 []FingerprintSample    `json:"samples"`
	Warnings                []string               `json:"warnings"`
	MedianTTFTMS            *int64                 `json:"median_ttft_ms,omitempty"`
	MedianTokensPerSecond   *float64               `json:"median_tokens_per_second,omitempty"`
	SpeedEstimated          bool                   `json:"speed_estimated,omitempty"`
	DetectorBuiltAt         string                 `json:"detector_built_at,omitempty"`
	DetectorModelCount      int                    `json:"detector_model_count,omitempty"`
	Error                   string                 `json:"error,omitempty"`
	SequenceAutocorrelation *float64               `json:"sequence_autocorrelation,omitempty"`
	SequenceSmallStepShare  *float64               `json:"sequence_small_step_share,omitempty"`
}

// HistoryBatch groups results started from the same UI batch.
type HistoryBatch struct {
	ID        string              `json:"id"`
	CreatedAt string              `json:"created_at"`
	Effort    string              `json:"effort,omitempty"`
	Items     []FingerprintResult `json:"items"`
}

// HistoryResponse is the persisted test records payload.
type HistoryResponse struct {
	Batches []HistoryBatch `json:"batches"`
}
