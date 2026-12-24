package accounttest

// CapabilityJSONField is one expected key/value pair for a strict JSON answer.
type CapabilityJSONField struct {
	Name  string `json:"name"`
	Value any    `json:"value"`
}

// CapabilityRule mirrors one Cockpit Tools benchmark grading rule.
type CapabilityRule struct {
	Kind    string                `json:"kind"`
	Count   int                   `json:"count,omitempty"`
	Answer  string                `json:"answer,omitempty"`
	Answers []string              `json:"answers,omitempty"`
	Fields  []CapabilityJSONField `json:"fields,omitempty"`
}

// CapabilityCatalogCase is one fixed benchmark prompt with its immutable grader contract.
type CapabilityCatalogCase struct {
	ID             string           `json:"id"`
	Suite          string           `json:"suite"`
	LabelKey       string           `json:"label_key"`
	LabelNumber    *int             `json:"label_number"`
	SourceID       string           `json:"source_id"`
	SourceURL      string           `json:"source_url"`
	SourceRevision string           `json:"source_revision"`
	Release        string           `json:"release"`
	GraderVersion  string           `json:"grader_version"`
	Prompt         string           `json:"prompt"`
	Rules          []CapabilityRule `json:"rules"`
	Reference      *string          `json:"reference"`
	Selectable     bool             `json:"selectable"`
	Legacy         bool             `json:"legacy"`
	Grader         string           `json:"grader"`
	Custom         bool             `json:"custom,omitempty"`
}

// CapabilityCatalog is the full Cockpit Tools capability benchmark catalog.
type CapabilityCatalog struct {
	Schema               string                  `json:"schema"`
	Upstream             map[string]any          `json:"upstream"`
	DeliveryInstructions string                  `json:"delivery_instructions"`
	Cases                []CapabilityCatalogCase `json:"cases"`
	DefaultCaseIDs       []string                `json:"default_case_ids"`
	FullCaseIDs          []string                `json:"full_case_ids"`
	ManualCaseIDs        []string                `json:"manual_case_ids"`
	Notices              map[string]any          `json:"notices"`
}

// CapabilityRunRequest starts one multi-case capability benchmark against a saved channel key.
type CapabilityRunRequest struct {
	BatchID      string   `json:"batch_id"`
	ChannelID    int      `json:"channel_id" binding:"required"`
	KeyName      string   `json:"key_name"`
	Model        string   `json:"model" binding:"required"`
	Protocol     uint8    `json:"protocol"`
	Effort       string   `json:"effort"`
	CaseIDs      []string `json:"case_ids"`
	CustomPrompt string   `json:"custom_prompt"`
}

// CapabilityScoreCheck is one rule or field check produced by the local strict grader.
type CapabilityScoreCheck struct {
	Kind      string  `json:"kind"`
	Passed    bool    `json:"passed"`
	Dimension string  `json:"dimension"`
	Field     string  `json:"field,omitempty"`
	Count     *int    `json:"count,omitempty"`
	Expected  *string `json:"expected,omitempty"`
	Actual    *string `json:"actual,omitempty"`
}

// CapabilityScore mirrors Cockpit Tools' cockpit-strict-v1 / cockpit-exact-v2 score result.
type CapabilityScore struct {
	Version string                 `json:"version"`
	Format  *string                `json:"format"`
	Answer  *string                `json:"answer"`
	Status  string                 `json:"status"`
	Passed  int                    `json:"passed"`
	Total   int                    `json:"total"`
	Checks  []CapabilityScoreCheck `json:"checks"`
}

// CapabilityUsage is the normalized token usage of one benchmark reply.
type CapabilityUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

// CapabilityCaseResult is one benchmark case's reply, local grade and telemetry.
type CapabilityCaseResult struct {
	CaseID        string           `json:"case_id"`
	Suite         string           `json:"suite"`
	LabelKey      string           `json:"label_key,omitempty"`
	Prompt        string           `json:"prompt,omitempty"`
	Graded        bool             `json:"graded"`
	Status        string           `json:"status"`
	Score         *CapabilityScore `json:"score,omitempty"`
	Reply         string           `json:"reply,omitempty"`
	ResponseModel string           `json:"response_model,omitempty"`
	ResponseID    string           `json:"response_id,omitempty"`
	Usage         *CapabilityUsage `json:"usage,omitempty"`
	DurationMS    int64            `json:"duration_ms"`
	Error         string           `json:"error,omitempty"`
}

// CapabilityCategory aggregates checks for one benchmark suite.
type CapabilityCategory struct {
	Suite          string   `json:"suite"`
	TotalCases     int      `json:"total_cases"`
	CompletedCases int      `json:"completed_cases"`
	FailedCases    int      `json:"failed_cases"`
	ManualCases    int      `json:"manual_cases"`
	GradedCases    int      `json:"graded_cases"`
	PassedCases    int      `json:"passed_cases"`
	PartialCases   int      `json:"partial_cases"`
	FailedScore    int      `json:"failed_score_cases"`
	InvalidCases   int      `json:"invalid_cases"`
	TooLongCases   int      `json:"too_long_cases"`
	PassedChecks   int      `json:"passed_checks"`
	TotalChecks    int      `json:"total_checks"`
	FormatPassed   int      `json:"format_passed"`
	FormatTotal    int      `json:"format_total"`
	AnswerPassed   int      `json:"answer_passed"`
	AnswerTotal    int      `json:"answer_total"`
	Score          *float64 `json:"score"`
	Verdict        string   `json:"verdict"`
}

// CapabilityAggregate is the per-account/per-model capability summary across selected cases.
type CapabilityAggregate struct {
	TotalCases     int                  `json:"total_cases"`
	CompletedCases int                  `json:"completed_cases"`
	FailedCases    int                  `json:"failed_cases"`
	GradedCases    int                  `json:"graded_cases"`
	ManualCases    int                  `json:"manual_cases"`
	PassedCases    int                  `json:"passed_cases"`
	PartialCases   int                  `json:"partial_cases"`
	FailedScore    int                  `json:"failed_score_cases"`
	InvalidCases   int                  `json:"invalid_cases"`
	TooLongCases   int                  `json:"too_long_cases"`
	PassedChecks   int                  `json:"passed_checks"`
	TotalChecks    int                  `json:"total_checks"`
	FormatPassed   int                  `json:"format_passed"`
	FormatTotal    int                  `json:"format_total"`
	AnswerPassed   int                  `json:"answer_passed"`
	AnswerTotal    int                  `json:"answer_total"`
	Score          *float64             `json:"score"`
	Verdict        string               `json:"verdict"`
	Categories     []CapabilityCategory `json:"categories"`
}

// CapabilityResult is the full capability benchmark result for one channel-key-model target.
type CapabilityResult struct {
	ID           string                 `json:"id"`
	BatchID      string                 `json:"batch_id"`
	ChannelID    int                    `json:"channel_id"`
	ChannelName  string                 `json:"channel_name"`
	KeyName      string                 `json:"key_name"`
	Model        string                 `json:"model"`
	Protocol     uint8                  `json:"protocol"`
	Effort       string                 `json:"effort,omitempty"`
	CaseIDs      []string               `json:"case_ids"`
	CustomPrompt string                 `json:"custom_prompt,omitempty"`
	Status       string                 `json:"status"`
	StartedAt    string                 `json:"started_at"`
	FinishedAt   string                 `json:"finished_at"`
	DurationMS   int64                  `json:"duration_ms"`
	Aggregate    CapabilityAggregate    `json:"aggregate"`
	Cases        []CapabilityCaseResult `json:"cases"`
	Error        string                 `json:"error,omitempty"`
}

// CapabilityHistoryBatch groups capability results started from the same UI batch.
type CapabilityHistoryBatch struct {
	ID           string             `json:"id"`
	CreatedAt    string             `json:"created_at"`
	Effort       string             `json:"effort,omitempty"`
	CaseIDs      []string           `json:"case_ids"`
	CustomPrompt string             `json:"custom_prompt,omitempty"`
	Items        []CapabilityResult `json:"items"`
}

// CapabilityHistoryResponse is the persisted capability test history.
type CapabilityHistoryResponse struct {
	Batches []CapabilityHistoryBatch `json:"batches"`
}
