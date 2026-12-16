// package v1beta provides streamlined workflow orchestration for multi-agent systems.
// This file consolidates workflow functionality into a clean, easy-to-use interface.
package v1beta

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/agenticgokit/agenticgokit/internal/observability"
)

// =============================================================================
// WORKFLOW INTERFACE
// =============================================================================

// Workflow defines the interface for multi-agent workflow orchestration
// This provides a simplified interface for sequential, parallel, DAG, and loop workflows
type Workflow interface {
	// Run executes the workflow with the given input
	Run(ctx context.Context, input string) (*WorkflowResult, error)

	// RunStream executes the workflow with streaming output
	RunStream(ctx context.Context, input string, opts ...StreamOption) (Stream, error)

	// AddStep adds a step to the workflow
	// For sequential/loop workflows, steps are added in order
	// For parallel workflows, all steps run concurrently
	// For DAG workflows, steps should specify dependencies
	AddStep(step WorkflowStep) error

	// SetMemory configures shared memory for the workflow
	SetMemory(memory Memory)

	// SetLoopCondition configures a custom loop exit condition (only for Loop mode workflows)
	SetLoopCondition(condition LoopConditionFunc) error

	// GetConfig returns the workflow configuration
	GetConfig() *WorkflowConfig

	// Memory returns the shared memory provider for the workflow
	Memory() Memory

	// Lifecycle methods
	Initialize(ctx context.Context) error
	Shutdown(ctx context.Context) error
}

// WorkflowStep represents a single step in a workflow
type WorkflowStep struct {
	Name         string                                       // Step identifier
	Agent        Agent                                        // Agent to execute this step
	Condition    func(context.Context, *WorkflowContext) bool // Optional condition function
	Dependencies []string                                     // Dependencies for DAG workflows
	Transform    func(string) string                          // Optional input transformation
	Metadata     map[string]interface{}                       // Additional step metadata
}

// IterationExitReason indicates why a loop workflow terminated
type IterationExitReason string

const (
	ExitMaxIterations    IterationExitReason = "max_iterations"    // Loop reached MaxIterations limit
	ExitConditionMet     IterationExitReason = "condition_met"     // Custom LoopCondition returned false
	ExitError            IterationExitReason = "error"             // Error occurred during execution
	ExitContextCancelled IterationExitReason = "context_cancelled" // Context was cancelled
)

// IterationInfo contains metadata about loop workflow execution
type IterationInfo struct {
	TotalIterations    int                    `json:"total_iterations"`    // Number of iterations executed
	ExitReason         IterationExitReason    `json:"exit_reason"`         // Why the loop stopped
	LastIterationNum   int                    `json:"last_iteration_num"`  // Last iteration number (0-indexed)
	ConvergenceMetrics map[string]interface{} `json:"convergence_metrics"` // Optional custom metrics
}

// WorkflowResult represents the result of workflow execution
type WorkflowResult struct {
	Success       bool                   `json:"success"`
	FinalOutput   string                 `json:"final_output"`
	StepResults   []StepResult           `json:"step_results"`
	Duration      time.Duration          `json:"duration"`
	TotalTokens   int                    `json:"total_tokens"`
	ExecutionPath []string               `json:"execution_path"` // Order of executed steps
	Metadata      map[string]interface{} `json:"metadata"`
	Error         string                 `json:"error,omitempty"`
	IterationInfo *IterationInfo         `json:"iteration_info,omitempty"` // Loop-specific metadata (nil for non-loop workflows)
}

// StepResult represents the result of a single workflow step
type StepResult struct {
	StepName  string        `json:"step_name"`
	Success   bool          `json:"success"`
	Output    string        `json:"output"`
	Duration  time.Duration `json:"duration"`
	Tokens    int           `json:"tokens"`
	Error     string        `json:"error,omitempty"`
	Skipped   bool          `json:"skipped,omitempty"`
	Timestamp time.Time     `json:"timestamp"`
}

// WorkflowContext provides shared context across workflow steps
type WorkflowContext struct {
	WorkflowID   string                 // Unique workflow execution ID
	SharedMemory Memory                 // Shared memory across steps
	StepResults  map[string]*StepResult // Results from completed steps
	Variables    map[string]interface{} // Shared variables
	CurrentStep  string                 // Currently executing step
	IterationNum int                    // For loop workflows
	mu           sync.RWMutex           // Protects concurrent access
}

// Get retrieves a variable from the workflow context
func (wc *WorkflowContext) Get(key string) (interface{}, bool) {
	wc.mu.RLock()
	defer wc.mu.RUnlock()
	val, ok := wc.Variables[key]
	return val, ok
}

// Set stores a variable in the workflow context
func (wc *WorkflowContext) Set(key string, value interface{}) {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	wc.Variables[key] = value
}

// GetStepResult retrieves the result of a completed step
func (wc *WorkflowContext) GetStepResult(stepName string) (*StepResult, bool) {
	wc.mu.RLock()
	defer wc.mu.RUnlock()
	result, ok := wc.StepResults[stepName]
	return result, ok
}

// =============================================================================
// FACTORY FUNCTIONS
// =============================================================================

// NewSequentialWorkflow creates a workflow that executes steps in order
func NewSequentialWorkflow(config *WorkflowConfig) (Workflow, error) {
	if config == nil {
		config = &WorkflowConfig{
			Mode:          Sequential,
			Timeout:       60 * time.Second,
			MaxIterations: 1,
		}
	}
	config.Mode = Sequential
	return newBasicWorkflow(config)
}

// NewParallelWorkflow creates a workflow that executes all steps concurrently
func NewParallelWorkflow(config *WorkflowConfig) (Workflow, error) {
	if config == nil {
		config = &WorkflowConfig{
			Mode:    Parallel,
			Timeout: 60 * time.Second,
		}
	}
	config.Mode = Parallel
	return newBasicWorkflow(config)
}

// NewDAGWorkflow creates a workflow that executes steps based on dependencies
func NewDAGWorkflow(config *WorkflowConfig) (Workflow, error) {
	if config == nil {
		config = &WorkflowConfig{
			Mode:    DAG,
			Timeout: 120 * time.Second,
		}
	}
	config.Mode = DAG
	return newBasicWorkflow(config)
}

// NewLoopWorkflow creates a workflow that repeats steps until a condition is met
func NewLoopWorkflow(config *WorkflowConfig) (Workflow, error) {
	if config == nil {
		config = &WorkflowConfig{
			Mode:          Loop,
			Timeout:       120 * time.Second,
			MaxIterations: 10,
		}
	}
	config.Mode = Loop
	return newBasicWorkflow(config)
}

// NewLoopWorkflowWithCondition creates a loop workflow with a custom exit condition
func NewLoopWorkflowWithCondition(config *WorkflowConfig, condition LoopConditionFunc) (Workflow, error) {
	if config == nil {
		config = &WorkflowConfig{
			Mode:          Loop,
			Timeout:       120 * time.Second,
			MaxIterations: 10,
		}
	}
	config.Mode = Loop
	config.LoopCondition = condition
	return newBasicWorkflow(config)
}

// NewWorkflow creates a workflow with the specified configuration
func NewWorkflow(config *WorkflowConfig) (Workflow, error) {
	if config == nil {
		return nil, fmt.Errorf("workflow configuration is required")
	}

	// Use factory if registered (for plugin-based implementations)
	if factory := getWorkflowFactory(); factory != nil {
		return factory(config)
	}

	// Return basic implementation
	return newBasicWorkflow(config)
}

// =============================================================================
// BASIC WORKFLOW IMPLEMENTATION
// =============================================================================

// basicWorkflow provides a straightforward workflow implementation
type basicWorkflow struct {
	config  *WorkflowConfig
	steps   []WorkflowStep
	memory  Memory
	context *WorkflowContext
	mu      sync.RWMutex
}

// newBasicWorkflow creates a new basic workflow implementation
func newBasicWorkflow(config *WorkflowConfig) (*basicWorkflow, error) {
	if config == nil {
		return nil, fmt.Errorf("workflow configuration is required")
	}

	return &basicWorkflow{
		config: config,
		steps:  make([]WorkflowStep, 0),
		context: &WorkflowContext{
			WorkflowID:  fmt.Sprintf("wf_%d", time.Now().UnixNano()),
			StepResults: make(map[string]*StepResult),
			Variables:   make(map[string]interface{}),
		},
	}, nil
}

// Run implements Workflow.Run
func (w *basicWorkflow) Run(ctx context.Context, input string) (*WorkflowResult, error) {
	startTime := time.Now()

	// Apply timeout from config
	if w.config.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, w.config.Timeout)
		defer cancel()
	}

	// Initialize workflow context
	w.context.Set("initial_input", input)
	w.context.Set("start_time", startTime)

	// Execute based on workflow mode
	var stepResults []StepResult
	var finalOutput string
	var err error

	switch w.config.Mode {
	case Sequential:
		stepResults, finalOutput, err = w.executeSequential(ctx, input)
	case Parallel:
		stepResults, finalOutput, err = w.executeParallel(ctx, input)
	case DAG:
		stepResults, finalOutput, err = w.executeDAG(ctx, input)
	case Loop:
		stepResults, finalOutput, err = w.executeLoop(ctx, input)
	default:
		return nil, fmt.Errorf("unsupported workflow mode: %s", w.config.Mode)
	}

	// Build execution path
	executionPath := make([]string, 0, len(stepResults))
	totalTokens := 0
	for _, result := range stepResults {
		if !result.Skipped {
			executionPath = append(executionPath, result.StepName)
			totalTokens += result.Tokens
		}
	}

	// Get iteration info if this was a loop workflow
	var iterationInfo *IterationInfo
	if w.config.Mode == Loop {
		if info, ok := w.context.Get("iteration_info"); ok {
			if typedInfo, ok := info.(*IterationInfo); ok {
				iterationInfo = typedInfo
			}
		}
	}

	return &WorkflowResult{
		Success:       err == nil,
		FinalOutput:   finalOutput,
		StepResults:   stepResults,
		Duration:      time.Since(startTime),
		TotalTokens:   totalTokens,
		ExecutionPath: executionPath,
		Metadata: map[string]interface{}{
			"workflow_id": w.context.WorkflowID,
			"mode":        string(w.config.Mode),
		},
		Error:         errToString(err),
		IterationInfo: iterationInfo, // Populated for Loop workflows
	}, err
}

// RunStream implements Workflow.RunStream
func (w *basicWorkflow) RunStream(ctx context.Context, input string, opts ...StreamOption) (Stream, error) {
	var tracerShutdown func(context.Context) error
	// Setup workflow-level observability if enabled
	if traceEnv := os.Getenv("AGK_TRACE"); traceEnv == "true" {
		// Create or reuse run ID
		runID := os.Getenv("AGK_RUN_ID")
		if runID == "" {
			runID = fmt.Sprintf("run-%d", time.Now().UnixNano())
			_ = os.Setenv("AGK_RUN_ID", runID)
		}
		ctx = observability.WithRunID(ctx, runID)

		exporter := os.Getenv("AGK_TRACE_EXPORTER")
		if exporter == "" {
			exporter = "file"
		}

		endpoint := os.Getenv("AGK_TRACE_ENDPOINT")
		filePath := os.Getenv("AGK_TRACE_FILEPATH")

		if exporter == "file" && filePath == "" {
			runDir := filepath.Join(".agk", "runs", runID)
			if err := os.MkdirAll(runDir, 0755); err == nil {
				filePath = filepath.Join(runDir, "trace.jsonl")
				_ = os.Setenv("AGK_TRACE_FILEPATH", filePath)
			}
		}

		if (exporter == "otlp" || exporter == "otlphttp") && endpoint == "" {
			endpoint = "http://localhost:4318"
		}

		sampleRate := 1.0
		if sampleRateStr := os.Getenv("AGK_TRACE_SAMPLE"); sampleRateStr != "" {
			if rate, err := strconv.ParseFloat(sampleRateStr, 64); err == nil {
				sampleRate = rate
			}
		}

		env := os.Getenv("AGK_ENV")
		if env == "" {
			env = "dev"
		}

		tracerConfig := observability.TracerConfig{
			ServiceName:    "workflow",
			ServiceVersion: "1.0.0",
			Environment:    env,
			Exporter:       exporter,
			Endpoint:       endpoint,
			FilePath:       filePath,
			SampleRate:     sampleRate,
		}

		if shutdown, err := observability.SetupTracer(ctx, tracerConfig); err == nil {
			tracerShutdown = shutdown
			_ = os.Setenv("AGK_TRACER_READY", "1")
			fmt.Printf("🔍 Workflow tracing enabled: exporter=%s, runID=%s\n", exporter, runID)
		}
	}

	// Use the original context for agent execution
	// Let individual agents handle their own timeouts
	agentCtx := ctx

	// Create stream using the original context
	metadata := &StreamMetadata{
		AgentName: fmt.Sprintf("workflow_%s", w.config.Mode),
		StartTime: time.Now(),
		Extra: map[string]interface{}{
			"workflow_id": w.context.WorkflowID,
			"mode":        string(w.config.Mode),
		},
	}

	stream, writer := NewStream(agentCtx, metadata, opts...)

	// Start workflow execution in goroutine
	go func() {
		defer writer.Close()
		// Ensure tracer flushes at the end of workflow execution
		defer func() {
			if tracerShutdown != nil {
				_ = tracerShutdown(context.Background())
			}
		}()
		startTime := time.Now()

		// Debug: Check if context is already cancelled
		select {
		case <-agentCtx.Done():
			err := fmt.Errorf("agent context already cancelled before workflow start: %w", agentCtx.Err())
			writer.Write(&StreamChunk{
				Type:  ChunkTypeError,
				Error: err,
			})
			writer.CloseWithError(err)
			return
		default:
		}

		// Initialize workflow context
		w.context.Set("initial_input", input)
		w.context.Set("start_time", startTime)

		// Emit workflow start
		writer.Write(&StreamChunk{
			Type:    ChunkTypeMetadata,
			Content: fmt.Sprintf("Starting %s workflow", w.config.Mode),
			Metadata: map[string]interface{}{
				"workflow_id": w.context.WorkflowID,
				"mode":        string(w.config.Mode),
				"steps":       len(w.steps),
			},
		})

		// Execute based on workflow mode
		var stepResults []StepResult
		var finalOutput string
		var err error

		switch w.config.Mode {
		case Sequential:
			stepResults, finalOutput, err = w.executeSequentialStreaming(agentCtx, input, writer)
		case Parallel:
			stepResults, finalOutput, err = w.executeParallelStreaming(agentCtx, input, writer)
		case DAG:
			stepResults, finalOutput, err = w.executeDAGStreaming(agentCtx, input, writer)
		case Loop:
			stepResults, finalOutput, err = w.executeLoopStreaming(agentCtx, input, writer)
		default:
			err = fmt.Errorf("unsupported workflow mode: %s", w.config.Mode)
		}

		if err != nil {
			writer.Write(&StreamChunk{
				Type:  ChunkTypeError,
				Error: err,
			})
			writer.CloseWithError(err)
			return
		}

		// Emit final text chunk
		writer.Write(&StreamChunk{
			Type:    ChunkTypeText,
			Content: finalOutput,
		})

		// Emit done chunk
		writer.Write(&StreamChunk{
			Type: ChunkTypeDone,
		})

		// Build result
		executionPath := make([]string, 0, len(stepResults))
		totalTokens := 0
		for _, result := range stepResults {
			if !result.Skipped {
				executionPath = append(executionPath, result.StepName)
				totalTokens += result.Tokens
			}
		}

		workflowResult := &WorkflowResult{
			Success:       true,
			FinalOutput:   finalOutput,
			StepResults:   stepResults,
			Duration:      time.Since(startTime),
			TotalTokens:   totalTokens,
			ExecutionPath: executionPath,
			Metadata: map[string]interface{}{
				"workflow_id": w.context.WorkflowID,
				"mode":        string(w.config.Mode),
				"streamed":    true,
			},
		}

		// Convert to Result and set on stream
		result := &Result{
			Success:  true,
			Content:  finalOutput,
			Duration: time.Since(startTime),
			Metadata: workflowResult.Metadata,
		}

		if s, ok := stream.(*basicStream); ok {
			s.SetResult(result)
		}
	}()

	return stream, nil
}

// safeStreamWrite writes to the stream with panic recovery
func safeStreamWrite(writer StreamWriter, chunk *StreamChunk, stepName string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("stream write panic in step %s: %v", stepName, r)
		}
	}()

	if writer != nil && chunk != nil {
		writer.Write(chunk)
	}
	return nil
}

// executeSequentialStreaming runs steps one after another with streaming
func (w *basicWorkflow) executeSequentialStreaming(ctx context.Context, input string, writer StreamWriter) ([]StepResult, string, error) {
	tracer := otel.Tracer("agenticgokit")
	workflowStartTime := time.Now()
	ctx, span := tracer.Start(ctx, "agk.workflow.sequential",
		trace.WithAttributes(
			attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
			attribute.String(observability.AttrWorkflowMode, "sequential"),
			attribute.Int(observability.AttrWorkflowStepCount, len(w.steps)),
			attribute.Int(observability.AttrWorkflowTimeout, int(w.config.Timeout.Seconds())),
		))
	defer func() {
		span.SetAttributes(
			attribute.Int64(observability.AttrWorkflowLatencyMs, time.Since(workflowStartTime).Milliseconds()),
		)
		span.End()
	}()

	w.mu.RLock()
	steps := w.steps
	w.mu.RUnlock()

	results := make([]StepResult, 0, len(steps))
	currentInput := input

	for i, step := range steps {
		// Check context cancellation
		select {
		case <-ctx.Done():
			contextErr := fmt.Errorf("sequential workflow cancelled at step %d/%d (%s): %w", i+1, len(steps), step.Name, ctx.Err())
			span.SetStatus(codes.Error, "context cancelled")
			span.RecordError(contextErr)
			return results, currentInput, contextErr
		default:
		}

		// Create step span
		stepStartTime := time.Now()
		stepCtx, stepSpan := tracer.Start(ctx, "agk.workflow.step",
			trace.WithAttributes(
				attribute.String(observability.AttrWorkflowStepName, step.Name),
				attribute.Int(observability.AttrWorkflowStepIndex, i),
				attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
			))

		// Emit step start with safe writing
		stepStartChunk := &StreamChunk{
			Type:    ChunkTypeMetadata,
			Content: fmt.Sprintf("Step %d/%d: %s", i+1, len(steps), step.Name),
			Metadata: map[string]interface{}{
				"step_name":   step.Name,
				"step_index":  i,
				"total_steps": len(steps),
			},
		}

		if writeErr := safeStreamWrite(writer, stepStartChunk, step.Name); writeErr != nil {
			// Log warning but continue execution
			fmt.Printf("Warning: Failed to write step start chunk: %v\n", writeErr)
		}

		// Apply input transformation
		stepInput := currentInput
		if step.Transform != nil {
			transformStartTime := time.Now()
			_, transformSpan := tracer.Start(stepCtx, "agk.workflow.transform",
				trace.WithAttributes(
					attribute.String(observability.AttrWorkflowStepName, step.Name),
					attribute.Int(observability.AttrWorkflowStepIndex, i),
				))
			stepInput = step.Transform(currentInput)
			transformSpan.SetAttributes(
				attribute.Int(observability.AttrWorkflowInputBytes, len(currentInput)),
				attribute.Int(observability.AttrWorkflowOutputBytes, len(stepInput)),
				attribute.Int64(observability.AttrWorkflowLatencyMs, time.Since(transformStartTime).Milliseconds()),
			)
			transformSpan.End()
		}

		// Execute step with streaming if agent supports it
		stepResult, output, err := w.executeStepStreaming(stepCtx, step, stepInput, writer)
		stepDuration := time.Since(stepStartTime)
		results = append(results, stepResult)

		// Record step span attributes
		inputSize := len(stepInput)
		outputSize := len(output)
		stepSpan.SetAttributes(
			attribute.Int(observability.AttrWorkflowInputBytes, inputSize),
			attribute.Int(observability.AttrWorkflowOutputBytes, outputSize),
			attribute.Int64(observability.AttrWorkflowLatencyMs, stepDuration.Milliseconds()),
			attribute.Bool(observability.AttrWorkflowSuccess, stepResult.Success),
			attribute.Int(observability.AttrWorkflowTokensUsed, stepResult.Tokens),
		)

		if err != nil {
			stepSpan.SetStatus(codes.Error, err.Error())
			stepSpan.RecordError(err)
			stepSpan.End()
			span.SetStatus(codes.Error, "step failed")
			span.RecordError(err)
			// Enhanced error with step context
			stepErr := fmt.Errorf("sequential workflow step %d/%d (%s) failed after processing %d steps: %w",
				i+1, len(steps), step.Name, len(results), err)
			return results, currentInput, stepErr
		}

		stepSpan.End()
		currentInput = output
	}

	span.SetAttributes(
		attribute.Int(observability.AttrWorkflowCompletedSteps, len(results)),
		attribute.Bool(observability.AttrWorkflowSuccess, true),
	)
	span.SetStatus(codes.Ok, "workflow completed successfully")

	return results, currentInput, nil
}

// executeParallelStreaming runs all steps concurrently with streaming
func (w *basicWorkflow) executeParallelStreaming(ctx context.Context, input string, writer StreamWriter) ([]StepResult, string, error) {
	tracer := otel.Tracer("agenticgokit")
	workflowStartTime := time.Now()
	ctx, span := tracer.Start(ctx, "agk.workflow.parallel",
		trace.WithAttributes(
			attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
			attribute.String(observability.AttrWorkflowMode, "parallel"),
			attribute.Int(observability.AttrWorkflowStepCount, len(w.steps)),
			attribute.Int(observability.AttrWorkflowTimeout, int(w.config.Timeout.Seconds())),
		))
	defer func() {
		span.SetAttributes(
			attribute.Int64(observability.AttrWorkflowLatencyMs, time.Since(workflowStartTime).Milliseconds()),
		)
		span.End()
	}()

	w.mu.RLock()
	steps := w.steps
	w.mu.RUnlock()

	if len(steps) == 0 {
		span.SetStatus(codes.Ok, "no steps to execute")
		return []StepResult{}, input, nil
	}

	results := make([]StepResult, len(steps))
	outputs := make([]string, len(steps))
	errors := make([]error, len(steps))

	var wg sync.WaitGroup
	for i, step := range steps {
		wg.Add(1)
		go func(idx int, s WorkflowStep) {
			defer wg.Done()

			stepStartTime := time.Now()
			stepCtx, stepSpan := tracer.Start(ctx, "agk.workflow.step",
				trace.WithAttributes(
					attribute.String(observability.AttrWorkflowStepName, s.Name),
					attribute.Int(observability.AttrWorkflowStepIndex, idx),
					attribute.Bool("agk.workflow.parallel_execution", true),
				))
			defer stepSpan.End()

			writer.Write(&StreamChunk{
				Type:    ChunkTypeMetadata,
				Content: fmt.Sprintf("Starting parallel step: %s", s.Name),
				Metadata: map[string]interface{}{
					"step_name": s.Name,
				},
			})

			// Apply input transformation
			stepInput := input
			if s.Transform != nil {
				transformStartTime := time.Now()
				_, transformSpan := tracer.Start(stepCtx, "agk.workflow.transform",
					trace.WithAttributes(
						attribute.String(observability.AttrWorkflowStepName, s.Name),
						attribute.Int(observability.AttrWorkflowStepIndex, idx),
					))
				stepInput = s.Transform(input)
				transformSpan.SetAttributes(
					attribute.Int(observability.AttrWorkflowInputBytes, len(input)),
					attribute.Int(observability.AttrWorkflowOutputBytes, len(stepInput)),
					attribute.Int64(observability.AttrWorkflowLatencyMs, time.Since(transformStartTime).Milliseconds()),
				)
				transformSpan.End()
			}

			result, output, err := w.executeStepStreaming(stepCtx, s, stepInput, writer)
			stepDuration := time.Since(stepStartTime)
			results[idx] = result
			outputs[idx] = output
			errors[idx] = err

			// Record step span attributes
			stepSpan.SetAttributes(
				attribute.Int(observability.AttrWorkflowInputBytes, len(stepInput)),
				attribute.Int(observability.AttrWorkflowOutputBytes, len(output)),
				attribute.Int64(observability.AttrWorkflowLatencyMs, stepDuration.Milliseconds()),
				attribute.Bool(observability.AttrWorkflowSuccess, err == nil),
				attribute.Int(observability.AttrWorkflowTokensUsed, result.Tokens),
			)

			if err != nil {
				stepSpan.SetStatus(codes.Error, err.Error())
				stepSpan.RecordError(err)
			} else {
				stepSpan.SetStatus(codes.Ok, "step completed")
			}
		}(i, step)
	}

	wg.Wait()

	// Emit sync point
	_, syncSpan := tracer.Start(ctx, "agk.workflow.sync",
		trace.WithAttributes(
			attribute.Int(observability.AttrWorkflowStepCount, len(steps)),
		))

	// Check for errors
	var firstErr error
	for i, err := range errors {
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("parallel step %s failed: %w", steps[i].Name, err)
			}
			syncSpan.RecordError(err)
		}
	}
	syncSpan.End()

	if firstErr != nil {
		span.SetStatus(codes.Error, "one or more steps failed")
		span.RecordError(firstErr)
		return results, "", firstErr
	}

	// Aggregate outputs
	finalOutput := ""
	for _, output := range outputs {
		if output != "" {
			finalOutput += output + "\n"
		}
	}

	span.SetAttributes(
		attribute.Int(observability.AttrWorkflowCompletedSteps, len(results)),
		attribute.Bool(observability.AttrWorkflowSuccess, true),
	)
	span.SetStatus(codes.Ok, "workflow completed successfully")

	return results, finalOutput, nil
}

// executeDAGStreaming runs steps based on dependency graph with streaming
func (w *basicWorkflow) executeDAGStreaming(ctx context.Context, input string, writer StreamWriter) ([]StepResult, string, error) {
	// For simplicity, delegate to sequential for now
	// Full DAG implementation would handle dependencies
	return w.executeSequentialStreaming(ctx, input, writer)
}

// executeLoopStreaming runs steps iteratively with streaming
func (w *basicWorkflow) executeLoopStreaming(ctx context.Context, input string, writer StreamWriter) ([]StepResult, string, error) {
	w.mu.RLock()
	maxIterations := w.config.MaxIterations
	loopCondition := w.config.LoopCondition
	w.mu.RUnlock()

	if maxIterations == 0 {
		maxIterations = 10 // Default max iterations
	}

	allResults := make([]StepResult, 0)
	currentInput := input
	iteration := 0
	var lastResult *WorkflowResult

	for iteration < maxIterations {
		// Check custom loop condition BEFORE executing iteration (except first iteration)
		if loopCondition != nil && iteration > 0 && lastResult != nil {
			shouldContinue, err := loopCondition(ctx, iteration, lastResult)
			if err != nil {
				return allResults, currentInput, fmt.Errorf("loop condition error at iteration %d: %w", iteration, err)
			}
			if !shouldContinue {
				// Condition met (e.g., "APPROVED" found) - exit loop
				writer.Write(&StreamChunk{
					Type:    ChunkTypeMetadata,
					Content: fmt.Sprintf("Loop exiting: condition met after %d iteration(s)", iteration),
					Metadata: map[string]interface{}{
						"exit_reason":      "condition_met",
						"total_iterations": iteration,
					},
				})
				break
			}
		}

		writer.Write(&StreamChunk{
			Type:    ChunkTypeMetadata,
			Content: fmt.Sprintf("Loop iteration %d/%d", iteration+1, maxIterations),
			Metadata: map[string]interface{}{
				"iteration": iteration + 1,
			},
		})

		iterStartTime := time.Now()

		// Execute all steps in sequence
		results, output, err := w.executeSequentialStreaming(ctx, currentInput, writer)
		allResults = append(allResults, results...)

		if err != nil {
			return allResults, currentInput, err
		}

		// Build WorkflowResult for condition evaluation on next iteration
		iterTokens := 0
		for _, res := range results {
			iterTokens += res.Tokens
		}

		lastResult = &WorkflowResult{
			Success:     true,
			FinalOutput: output,
			StepResults: results,
			TotalTokens: iterTokens,
			Duration:    time.Since(iterStartTime),
		}

		currentInput = output
		iteration++

		// Check for convergence (simplified fallback)
		if output == input {
			writer.Write(&StreamChunk{
				Type:    ChunkTypeMetadata,
				Content: fmt.Sprintf("Loop exiting: output converged after %d iteration(s)", iteration),
				Metadata: map[string]interface{}{
					"exit_reason":      "convergence",
					"total_iterations": iteration,
				},
			})
			break
		}
	}

	return allResults, currentInput, nil
}

// executeStepStreaming executes a single workflow step with streaming
func (w *basicWorkflow) executeStepStreaming(ctx context.Context, step WorkflowStep, input string, writer StreamWriter) (StepResult, string, error) {
	startTime := time.Now()

	// Inject shared memory into context so agent can access it
	if w.memory != nil {
		ctx = WithWorkflowMemory(ctx, w.memory)
	}

	// Check context cancellation before step execution
	select {
	case <-ctx.Done():
		contextErr := ctx.Err()
		stepErr := fmt.Errorf("step %s cancelled before execution: %w", step.Name, contextErr)
		return StepResult{
			StepName:  step.Name,
			Success:   false,
			Output:    "",
			Error:     stepErr.Error(),
			Timestamp: startTime,
			Duration:  time.Since(startTime),
		}, "", stepErr
	default:
	}

	// Check condition
	if step.Condition != nil && !step.Condition(ctx, w.context) {
		return StepResult{
			StepName:  step.Name,
			Success:   true,
			Skipped:   true,
			Timestamp: startTime,
			Duration:  time.Since(startTime),
		}, input, nil
	}

	// Apply transformation if provided
	if step.Transform != nil {
		input = step.Transform(input)
	}

	// Try to run with streaming if agent supports it
	stream, err := step.Agent.RunStream(ctx, input)
	if err != nil {
		// Enhanced error context
		enhancedErr := fmt.Errorf("step %s agent streaming failed: %w", step.Name, err)
		if ctx.Err() != nil {
			enhancedErr = fmt.Errorf("step %s cancelled during agent start (context: %v): %w", step.Name, ctx.Err(), err)
		}

		return StepResult{
			StepName:  step.Name,
			Success:   false,
			Output:    "",
			Error:     enhancedErr.Error(),
			Timestamp: startTime,
			Duration:  time.Since(startTime),
		}, "", enhancedErr
	}

	// Emit agent start lifecycle event
	startMetadata := map[string]interface{}{
		"step_name": step.Name,
	}
	if stepIndex, ok := w.context.Get("current_step_index"); ok {
		startMetadata["step_index"] = stepIndex
	}

	startChunk := &StreamChunk{
		Type:      ChunkTypeAgentStart,
		Timestamp: startTime,
		Metadata:  startMetadata,
	}
	if writeErr := safeStreamWrite(writer, startChunk, step.Name); writeErr != nil {
		fmt.Printf("Warning: Failed to write agent_start chunk for step %s: %v\n", step.Name, writeErr)
	}

	// Forward chunks from agent stream to workflow stream
	var output string
	chunkCount := 0
	for chunk := range stream.Chunks() {
		chunkCount++

		// Check for context cancellation during streaming
		select {
		case <-ctx.Done():
			contextErr := fmt.Errorf("step %s cancelled during streaming at chunk %d: %w", step.Name, chunkCount, ctx.Err())
			return StepResult{
				StepName:  step.Name,
				Success:   false,
				Output:    output,
				Error:     contextErr.Error(),
				Timestamp: startTime,
				Duration:  time.Since(startTime),
			}, output, contextErr
		default:
		}

		// Modify chunk metadata to include step name
		// IMPORTANT: Preserve existing step_name from nested workflows/agents
		// Only set step_name if not already present (for top-level agents)
		if chunk.Metadata == nil {
			chunk.Metadata = make(map[string]interface{})
		}
		if _, hasStepName := chunk.Metadata["step_name"]; !hasStepName {
			chunk.Metadata["step_name"] = step.Name
		}
		chunk.Metadata["chunk_count"] = chunkCount

		// Use safe stream writing
		if writeErr := safeStreamWrite(writer, chunk, step.Name); writeErr != nil {
			// Log warning but continue processing
			fmt.Printf("Warning: Failed to write chunk %d for step %s: %v\n", chunkCount, step.Name, writeErr)
		}

		// Collect text for final output
		if chunk.Type == ChunkTypeText || chunk.Type == ChunkTypeDelta {
			if chunk.Content != "" {
				output += chunk.Content
			} else {
				output += chunk.Delta
			}
		}
	}

	result, streamErr := stream.Wait()
	if streamErr != nil {
		// Enhanced error context for stream errors
		if ctx.Err() != nil {
			err = fmt.Errorf("step %s stream wait failed with context cancellation (context: %v): %w", step.Name, ctx.Err(), streamErr)
		} else {
			err = fmt.Errorf("step %s stream wait failed: %w", step.Name, streamErr)
		}
	}

	stepResult := StepResult{
		StepName:  step.Name,
		Success:   err == nil,
		Output:    output,
		Timestamp: startTime,
		Duration:  time.Since(startTime),
	}

	if result != nil {
		stepResult.Tokens = result.TokensUsed
	}

	if err != nil {
		stepResult.Error = err.Error()

		// Emit agent complete (failure) lifecycle event
		completeChunk := &StreamChunk{
			Type:      ChunkTypeAgentComplete,
			Timestamp: time.Now(),
			Metadata: map[string]interface{}{
				"step_name": step.Name,
				"success":   false,
				"duration":  stepResult.Duration.Seconds(),
				"error":     err.Error(),
			},
		}
		if writeErr := safeStreamWrite(writer, completeChunk, step.Name); writeErr != nil {
			fmt.Printf("Warning: Failed to write agent_complete chunk for step %s: %v\n", step.Name, writeErr)
		}

		// Log step failure with context
		return stepResult, "", fmt.Errorf("workflow step %s failed after %.2fs: %w", step.Name, time.Since(startTime).Seconds(), err)
	}

	// Emit agent complete (success) lifecycle event
	completeChunk := &StreamChunk{
		Type:      ChunkTypeAgentComplete,
		Timestamp: time.Now(),
		Metadata: map[string]interface{}{
			"step_name": step.Name,
			"success":   true,
			"duration":  stepResult.Duration.Seconds(),
			"tokens":    stepResult.Tokens,
		},
	}
	if writeErr := safeStreamWrite(writer, completeChunk, step.Name); writeErr != nil {
		fmt.Printf("Warning: Failed to write agent_complete chunk for step %s: %v\n", step.Name, writeErr)
	}

	// Store result in context
	w.context.mu.Lock()
	w.context.StepResults[step.Name] = &stepResult
	w.context.mu.Unlock()

	return stepResult, output, nil
}

// executeSequential runs steps one after another
func (w *basicWorkflow) executeSequential(ctx context.Context, input string) ([]StepResult, string, error) {
	tracer := otel.Tracer("agenticgokit")
	workflowStartTime := time.Now()
	ctx, span := tracer.Start(ctx, "agk.workflow.sequential",
		trace.WithAttributes(
			attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
			attribute.String(observability.AttrWorkflowMode, "sequential"),
			attribute.Int(observability.AttrWorkflowStepCount, len(w.steps)),
			attribute.Int(observability.AttrWorkflowTimeout, int(w.config.Timeout.Seconds())),
		))
	defer span.End()

	w.mu.RLock()
	steps := w.steps
	w.mu.RUnlock()

	results := make([]StepResult, 0, len(steps))
	currentInput := input

	for i, step := range steps {
		// Check context cancellation
		select {
		case <-ctx.Done():
			span.SetStatus(codes.Error, "context cancelled")
			span.RecordError(ctx.Err())
			return results, currentInput, ctx.Err()
		default:
		}

		// Check condition
		if step.Condition != nil && !step.Condition(ctx, w.context) {
			results = append(results, StepResult{
				StepName:  step.Name,
				Skipped:   true,
				Timestamp: time.Now(),
			})
			continue
		}

		// Create step span
		stepStartTime := time.Now()
		_, stepSpan := tracer.Start(ctx, "agk.workflow.step",
			trace.WithAttributes(
				attribute.String(observability.AttrWorkflowStepName, step.Name),
				attribute.Int(observability.AttrWorkflowStepIndex, i),
				attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
			))

		// Apply input transformation
		stepInput := currentInput
		if step.Transform != nil {
			// Record transformation
			transformStartTime := time.Now()
			_, transformSpan := tracer.Start(ctx, "agk.workflow.transform",
				trace.WithAttributes(
					attribute.String(observability.AttrWorkflowStepName, step.Name),
					attribute.Int(observability.AttrWorkflowStepIndex, i),
				))
			stepInput = step.Transform(currentInput)
			transformSpan.SetAttributes(
				attribute.Int(observability.AttrWorkflowInputBytes, len(currentInput)),
				attribute.Int(observability.AttrWorkflowOutputBytes, len(stepInput)),
				attribute.Int64(observability.AttrWorkflowLatencyMs, time.Since(transformStartTime).Milliseconds()),
			)
			transformSpan.End()
		}

		// Execute step
		result := w.executeStep(ctx, &step, stepInput)
		stepDuration := time.Since(stepStartTime)
		results = append(results, result)

		// Record step span attributes
		inputSize := len(stepInput)
		outputSize := len(result.Output)
		stepSpan.SetAttributes(
			attribute.Int(observability.AttrWorkflowInputBytes, inputSize),
			attribute.Int(observability.AttrWorkflowOutputBytes, outputSize),
			attribute.Int64(observability.AttrWorkflowLatencyMs, stepDuration.Milliseconds()),
			attribute.Bool(observability.AttrWorkflowSuccess, result.Success),
			attribute.Int(observability.AttrWorkflowTokensUsed, result.Tokens),
		)

		// Store result in context
		w.context.mu.Lock()
		w.context.StepResults[step.Name] = &result
		w.context.mu.Unlock()

		// Handle step errors
		if !result.Success {
			stepSpan.SetStatus(codes.Error, result.Error)
			stepSpan.RecordError(fmt.Errorf("%s", result.Error))
			stepSpan.End()
			span.SetStatus(codes.Error, fmt.Sprintf("step %s failed", step.Name))
			span.RecordError(fmt.Errorf("step %s failed: %s", step.Name, result.Error))
			return results, currentInput, fmt.Errorf("step %s failed: %s", step.Name, result.Error)
		}

		stepSpan.SetStatus(codes.Ok, "success")
		stepSpan.End()

		// Use output as input for next step
		currentInput = result.Output
	}

	// Record workflow duration and completion
	workflowDuration := time.Since(workflowStartTime)
	span.SetAttributes(
		attribute.Int64(observability.AttrWorkflowLatencyMs, workflowDuration.Milliseconds()),
		attribute.Int(observability.AttrWorkflowCompletedSteps, len(results)),
	)
	span.SetStatus(codes.Ok, "success")

	return results, currentInput, nil
}

// executeParallel runs all steps concurrently
func (w *basicWorkflow) executeParallel(ctx context.Context, input string) ([]StepResult, string, error) {
	tracer := otel.Tracer("agenticgokit")
	workflowStartTime := time.Now()
	ctx, span := tracer.Start(ctx, "agk.workflow.parallel",
		trace.WithAttributes(
			attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
			attribute.String(observability.AttrWorkflowMode, "parallel"),
			attribute.Int(observability.AttrWorkflowStepCount, len(w.steps)),
			attribute.Int(observability.AttrWorkflowTimeout, int(w.config.Timeout.Seconds())),
		))
	defer span.End()

	w.mu.RLock()
	steps := w.steps
	w.mu.RUnlock()

	results := make([]StepResult, len(steps))
	var wg sync.WaitGroup
	var mu sync.Mutex
	errors := make([]error, 0)
	syncStartTime := time.Now()

	for i, step := range steps {
		wg.Add(1)
		go func(idx int, s WorkflowStep) {
			defer wg.Done()

			// Check condition
			if s.Condition != nil && !s.Condition(ctx, w.context) {
				mu.Lock()
				results[idx] = StepResult{
					StepName:  s.Name,
					Skipped:   true,
					Timestamp: time.Now(),
				}
				mu.Unlock()
				return
			}

			// Create step span for this parallel execution
			stepStartTime := time.Now()
			_, stepSpan := tracer.Start(ctx, "agk.workflow.step",
				trace.WithAttributes(
					attribute.String(observability.AttrWorkflowStepName, s.Name),
					attribute.Int(observability.AttrWorkflowStepIndex, idx),
					attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
					attribute.Bool("agk.workflow.parallel_execution", true),
				))

			// Apply input transformation
			stepInput := input
			if s.Transform != nil {
				transformStartTime := time.Now()
				_, transformSpan := tracer.Start(ctx, "agk.workflow.transform",
					trace.WithAttributes(
						attribute.String(observability.AttrWorkflowStepName, s.Name),
						attribute.Int(observability.AttrWorkflowStepIndex, idx),
					))
				stepInput = s.Transform(input)
				transformSpan.SetAttributes(
					attribute.Int(observability.AttrWorkflowInputBytes, len(input)),
					attribute.Int(observability.AttrWorkflowOutputBytes, len(stepInput)),
					attribute.Int64(observability.AttrWorkflowLatencyMs, time.Since(transformStartTime).Milliseconds()),
				)
				transformSpan.End()
			}

			// Execute step
			result := w.executeStep(ctx, &s, stepInput)
			stepDuration := time.Since(stepStartTime)

			mu.Lock()
			results[idx] = result
			w.context.StepResults[s.Name] = &result
			if !result.Success {
				errors = append(errors, fmt.Errorf("step %s failed: %s", s.Name, result.Error))
			}
			mu.Unlock()

			// Record step span attributes
			inputSize := len(stepInput)
			outputSize := len(result.Output)
			stepSpan.SetAttributes(
				attribute.Int(observability.AttrWorkflowInputBytes, inputSize),
				attribute.Int(observability.AttrWorkflowOutputBytes, outputSize),
				attribute.Int64(observability.AttrWorkflowLatencyMs, stepDuration.Milliseconds()),
				attribute.Bool(observability.AttrWorkflowSuccess, result.Success),
				attribute.Int(observability.AttrWorkflowTokensUsed, result.Tokens),
			)

			if !result.Success {
				stepSpan.SetStatus(codes.Error, result.Error)
				stepSpan.RecordError(fmt.Errorf("%s", result.Error))
			} else {
				stepSpan.SetStatus(codes.Ok, "success")
			}
			stepSpan.End()
		}(i, step)
	}

	wg.Wait()

	// Record synchronization overhead
	syncDuration := time.Since(syncStartTime)
	_, syncSpan := tracer.Start(ctx, "agk.workflow.sync",
		trace.WithAttributes(
			attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
			attribute.Int64(observability.AttrWorkflowLatencyMs, syncDuration.Milliseconds()),
		))
	syncSpan.End()

	// Combine outputs (concatenate all successful outputs)
	var finalOutput string
	for _, result := range results {
		if result.Success && !result.Skipped {
			if finalOutput != "" {
				finalOutput += "\n"
			}
			finalOutput += result.Output
		}
	}

	// Return first error if any
	var err error
	if len(errors) > 0 {
		err = errors[0]
		span.SetStatus(codes.Error, err.Error())
		span.RecordError(err)
	} else {
		span.SetStatus(codes.Ok, "success")
	}

	// Record workflow duration and completion
	workflowDuration := time.Since(workflowStartTime)
	completedSteps := 0
	for _, result := range results {
		if !result.Skipped {
			completedSteps++
		}
	}

	span.SetAttributes(
		attribute.Int64(observability.AttrWorkflowLatencyMs, workflowDuration.Milliseconds()),
		attribute.Int(observability.AttrWorkflowCompletedSteps, completedSteps),
	)

	return results, finalOutput, err
}

// executeDAG runs steps based on dependency order
func (w *basicWorkflow) executeDAG(ctx context.Context, input string) ([]StepResult, string, error) {
	tracer := otel.Tracer("agenticgokit")
	workflowStartTime := time.Now()
	ctx, span := tracer.Start(ctx, "agk.workflow.dag",
		trace.WithAttributes(
			attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
			attribute.String(observability.AttrWorkflowMode, "dag"),
			attribute.Int(observability.AttrWorkflowStepCount, len(w.steps)),
			attribute.Int(observability.AttrWorkflowTimeout, int(w.config.Timeout.Seconds())),
		))
	defer span.End()

	w.mu.RLock()
	steps := w.steps
	w.mu.RUnlock()

	// Build dependency graph
	completed := make(map[string]bool)
	results := make([]StepResult, 0, len(steps))
	finalOutput := input
	stageNum := 0

	// Execute steps in dependency order
	for len(completed) < len(steps) {
		executed := false
		stageStartTime := time.Now()
		_, stageSpan := tracer.Start(ctx, "agk.workflow.stage",
			trace.WithAttributes(
				attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
				attribute.Int("agk.workflow.stage_number", stageNum),
			))

		for i, step := range steps {
			// Skip if already completed
			if completed[step.Name] {
				continue
			}

			// Check if all dependencies are satisfied
			canExecute := true
			for _, dep := range step.Dependencies {
				if !completed[dep] {
					canExecute = false
					break
				}
			}

			if !canExecute {
				continue
			}

			// Check condition
			if step.Condition != nil && !step.Condition(ctx, w.context) {
				result := StepResult{
					StepName:  step.Name,
					Skipped:   true,
					Timestamp: time.Now(),
				}
				results = append(results, result)
				completed[step.Name] = true
				executed = true
				continue
			}

			// Create step span
			stepStartTime := time.Now()
			_, stepSpan := tracer.Start(ctx, "agk.workflow.step",
				trace.WithAttributes(
					attribute.String(observability.AttrWorkflowStepName, step.Name),
					attribute.Int(observability.AttrWorkflowStepIndex, i),
					attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
					attribute.StringSlice("agk.workflow.dependencies", step.Dependencies),
				))

			// Build input from dependencies
			stepInput := w.buildInputFromDependencies(step.Dependencies, input)
			if step.Transform != nil {
				stepInput = step.Transform(stepInput)
			}

			// Execute step
			result := w.executeStep(ctx, &step, stepInput)
			results = append(results, result)
			stepDuration := time.Since(stepStartTime)

			// Store result
			w.context.mu.Lock()
			w.context.StepResults[step.Name] = &result
			w.context.mu.Unlock()

			// Record step span attributes
			inputSize := len(stepInput)
			outputSize := len(result.Output)
			stepSpan.SetAttributes(
				attribute.Int(observability.AttrWorkflowInputBytes, inputSize),
				attribute.Int(observability.AttrWorkflowOutputBytes, outputSize),
				attribute.Int64(observability.AttrWorkflowLatencyMs, stepDuration.Milliseconds()),
				attribute.Bool(observability.AttrWorkflowSuccess, result.Success),
				attribute.Int(observability.AttrWorkflowTokensUsed, result.Tokens),
			)

			completed[step.Name] = true
			executed = true

			if !result.Success {
				stepSpan.SetStatus(codes.Error, result.Error)
				stepSpan.RecordError(fmt.Errorf("%s", result.Error))
				stepSpan.End()
				stageSpan.SetStatus(codes.Error, result.Error)
				stageSpan.End()
				span.SetStatus(codes.Error, fmt.Sprintf("step %s failed", step.Name))
				span.RecordError(fmt.Errorf("step %s failed: %s", step.Name, result.Error))
				return results, finalOutput, fmt.Errorf("step %s failed: %s", step.Name, result.Error)
			}

			stepSpan.SetStatus(codes.Ok, "success")
			stepSpan.End()

			finalOutput = result.Output
		}

		// Record stage completion
		stageDuration := time.Since(stageStartTime)
		stageSpan.SetAttributes(
			attribute.Int64("agk.workflow.stage_duration_ms", stageDuration.Milliseconds()),
		)
		stageSpan.SetStatus(codes.Ok, "success")
		stageSpan.End()
		stageNum++

		// Check for deadlock (circular dependencies)
		if !executed {
			span.SetStatus(codes.Error, "workflow deadlock detected")
			span.RecordError(fmt.Errorf("circular dependencies or missing steps"))
			return results, finalOutput, fmt.Errorf("workflow deadlock detected: circular dependencies or missing steps")
		}

		// Check context cancellation
		select {
		case <-ctx.Done():
			span.SetStatus(codes.Error, "context cancelled")
			span.RecordError(ctx.Err())
			return results, finalOutput, ctx.Err()
		default:
		}
	}

	// Record workflow duration and completion
	workflowDuration := time.Since(workflowStartTime)
	span.SetAttributes(
		attribute.Int64(observability.AttrWorkflowLatencyMs, workflowDuration.Milliseconds()),
		attribute.Int("agk.workflow.stage_count", stageNum),
		attribute.Int(observability.AttrWorkflowCompletedSteps, len(results)),
	)
	span.SetStatus(codes.Ok, "success")

	return results, finalOutput, nil
}

// executeLoop repeats steps until max iterations or condition is met
func (w *basicWorkflow) executeLoop(ctx context.Context, input string) ([]StepResult, string, error) {
	tracer := otel.Tracer("agenticgokit")
	workflowStartTime := time.Now()
	ctx, span := tracer.Start(ctx, "agk.workflow.loop",
		trace.WithAttributes(
			attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
			attribute.String(observability.AttrWorkflowMode, "loop"),
			attribute.Int(observability.AttrWorkflowStepCount, len(w.steps)),
			attribute.Int("agk.workflow.max_iterations", w.config.MaxIterations),
			attribute.Int(observability.AttrWorkflowTimeout, int(w.config.Timeout.Seconds())),
		))
	defer span.End()

	maxIterations := w.config.MaxIterations
	if maxIterations <= 0 {
		maxIterations = 10
	}

	allResults := make([]StepResult, 0)
	currentInput := input
	var lastResult *WorkflowResult
	var exitReason IterationExitReason
	lastIterationExecuted := -1

	for iteration := 0; iteration < maxIterations; iteration++ {
		w.context.IterationNum = iteration

		// Check custom loop condition BEFORE executing iteration
		if w.config.LoopCondition != nil {
			conditionStartTime := time.Now()
			_, conditionSpan := tracer.Start(ctx, "agk.workflow.condition_check",
				trace.WithAttributes(
					attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
					attribute.Int("agk.workflow.iteration_number", iteration),
				))

			shouldContinue, err := w.config.LoopCondition(ctx, iteration, lastResult)
			conditionDuration := time.Since(conditionStartTime)

			conditionSpan.SetAttributes(
				attribute.Bool("agk.workflow.condition_satisfied", shouldContinue),
				attribute.Int64(observability.AttrWorkflowLatencyMs, conditionDuration.Milliseconds()),
			)

			if err != nil {
				exitReason = ExitError
				conditionSpan.SetStatus(codes.Error, err.Error())
				conditionSpan.RecordError(err)
				conditionSpan.End()
				// Store iteration info before returning error
				w.context.Set("iteration_info", &IterationInfo{
					TotalIterations:  lastIterationExecuted + 1,
					ExitReason:       exitReason,
					LastIterationNum: lastIterationExecuted,
				})
				span.SetStatus(codes.Error, fmt.Sprintf("loop condition error at iteration %d", iteration))
				span.RecordError(err)
				return allResults, currentInput, fmt.Errorf("loop condition error: %w", err)
			}

			conditionSpan.SetStatus(codes.Ok, "success")
			conditionSpan.End()

			if !shouldContinue {
				exitReason = ExitConditionMet
				break
			}
		}

		// Create iteration span
		lastIterationExecuted = iteration // Track that we're executing this iteration
		iterStartTime := time.Now()
		_, iterationSpan := tracer.Start(ctx, "agk.workflow.iteration",
			trace.WithAttributes(
				attribute.String(observability.AttrWorkflowID, w.context.WorkflowID),
				attribute.Int("agk.workflow.iteration_number", iteration),
			))

		iterResults, output, err := w.executeSequential(ctx, currentInput)
		iterDuration := time.Since(iterStartTime)
		allResults = append(allResults, iterResults...)

		if err != nil {
			iterationSpan.SetStatus(codes.Error, err.Error())
			iterationSpan.RecordError(err)
			iterationSpan.End()

			// Check if error is due to context cancellation
			if ctx.Err() != nil {
				exitReason = ExitContextCancelled
			} else {
				exitReason = ExitError
			}
			// Store iteration info before returning error
			w.context.Set("iteration_info", &IterationInfo{
				TotalIterations:  lastIterationExecuted + 1,
				ExitReason:       exitReason,
				LastIterationNum: lastIterationExecuted,
			})
			span.SetStatus(codes.Error, fmt.Sprintf("iteration %d failed", iteration))
			span.RecordError(err)
			return allResults, output, err
		}

		// Build WorkflowResult for condition evaluation on next iteration
		// Calculate total tokens from iteration results
		iterTokens := 0
		for _, res := range iterResults {
			iterTokens += res.Tokens
		}

		lastResult = &WorkflowResult{
			Success:     true,
			FinalOutput: output,
			StepResults: iterResults,
			TotalTokens: iterTokens,
			Duration:    time.Since(iterStartTime),
		}

		// Record iteration span attributes
		iterationSpan.SetAttributes(
			attribute.Int64(observability.AttrWorkflowLatencyMs, iterDuration.Milliseconds()),
			attribute.Bool(observability.AttrWorkflowSuccess, true),
			attribute.Int(observability.AttrWorkflowTokensUsed, iterTokens),
		)
		iterationSpan.SetStatus(codes.Ok, "success")
		iterationSpan.End()

		// Check context cancellation
		select {
		case <-ctx.Done():
			exitReason = ExitContextCancelled
			w.context.Set("iteration_info", &IterationInfo{
				TotalIterations:  lastIterationExecuted + 1,
				ExitReason:       exitReason,
				LastIterationNum: lastIterationExecuted,
			})
			span.SetStatus(codes.Error, "context cancelled")
			span.RecordError(ctx.Err())
			return allResults, output, ctx.Err()
		default:
		}

		// Check legacy loop condition (stored in context for backward compatibility)
		shouldContinue, _ := w.context.Get("loop_continue")
		if shouldContinue == false {
			exitReason = ExitConditionMet
			break
		}

		currentInput = output
	}

	// If loop completed without condition exit, it's max iterations
	if exitReason == "" {
		exitReason = ExitMaxIterations
	}

	// Store iteration info in context for result building
	iterInfo := &IterationInfo{
		TotalIterations:  lastIterationExecuted + 1,
		ExitReason:       exitReason,
		LastIterationNum: lastIterationExecuted,
	}
	w.context.Set("iteration_info", iterInfo)

	// Record workflow duration and completion
	workflowDuration := time.Since(workflowStartTime)
	span.SetAttributes(
		attribute.Int64(observability.AttrWorkflowLatencyMs, workflowDuration.Milliseconds()),
		attribute.Int("agk.workflow.total_iterations", iterInfo.TotalIterations),
		attribute.String("agk.workflow.exit_reason", string(iterInfo.ExitReason)),
		attribute.Int(observability.AttrWorkflowCompletedSteps, len(allResults)),
	)
	span.SetStatus(codes.Ok, string(exitReason))

	return allResults, currentInput, nil
}

// executeStep executes a single workflow step
func (w *basicWorkflow) executeStep(ctx context.Context, step *WorkflowStep, input string) StepResult {
	startTime := time.Now()
	w.context.mu.Lock()
	w.context.CurrentStep = step.Name
	w.context.mu.Unlock()

	// Inject shared memory into context so agent can access it
	if w.memory != nil {
		ctx = WithWorkflowMemory(ctx, w.memory)
	}

	// Store input in workflow memory if available
	if w.memory != nil {
		_ = w.memory.Store(ctx, input, WithContentType("workflow_step_input"), WithSource(step.Name))
	}

	// Execute the agent
	result, err := step.Agent.Run(ctx, input)

	stepResult := StepResult{
		StepName:  step.Name,
		Duration:  time.Since(startTime),
		Timestamp: startTime,
	}

	if err != nil {
		stepResult.Success = false
		stepResult.Error = err.Error()
		return stepResult
	}

	stepResult.Success = result.Success
	stepResult.Output = result.Content
	stepResult.Tokens = result.TokensUsed
	if result.Error != "" {
		stepResult.Error = result.Error
	}

	// Store output in workflow memory if available
	if w.memory != nil && stepResult.Success {
		_ = w.memory.Store(ctx, stepResult.Output, WithContentType("workflow_step_output"), WithSource(step.Name))
	}

	return stepResult
}

// buildInputFromDependencies creates input from completed dependency outputs
func (w *basicWorkflow) buildInputFromDependencies(deps []string, defaultInput string) string {
	if len(deps) == 0 {
		return defaultInput
	}

	// Combine outputs from all dependencies
	var combined string
	for _, dep := range deps {
		if result, ok := w.context.GetStepResult(dep); ok && result.Success {
			if combined != "" {
				combined += "\n"
			}
			combined += result.Output
		}
	}

	if combined == "" {
		return defaultInput
	}
	return combined
}

// AddStep implements Workflow.AddStep
func (w *basicWorkflow) AddStep(step WorkflowStep) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	// Validate step
	if step.Name == "" {
		return fmt.Errorf("step name is required")
	}
	if step.Agent == nil {
		return fmt.Errorf("step agent is required")
	}

	// Check for duplicate names
	for _, existing := range w.steps {
		if existing.Name == step.Name {
			return fmt.Errorf("step with name %s already exists", step.Name)
		}
	}

	w.steps = append(w.steps, step)
	return nil
}

// SetMemory implements Workflow.SetMemory
func (w *basicWorkflow) SetMemory(memory Memory) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.memory = memory
	w.context.SharedMemory = memory
}

// Memory implements Workflow.Memory
func (w *basicWorkflow) Memory() Memory {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.memory
}

// SetLoopCondition implements Workflow.SetLoopCondition
func (w *basicWorkflow) SetLoopCondition(condition LoopConditionFunc) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.config.Mode != Loop {
		return fmt.Errorf("SetLoopCondition only valid for Loop mode workflows, current mode: %s", w.config.Mode)
	}

	w.config.LoopCondition = condition
	return nil
}

// GetConfig implements Workflow.GetConfig
func (w *basicWorkflow) GetConfig() *WorkflowConfig {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.config
}

// Initialize implements Workflow.Initialize
func (w *basicWorkflow) Initialize(ctx context.Context) error {
	// Initialize all step agents
	for _, step := range w.steps {
		if err := step.Agent.Initialize(ctx); err != nil {
			return fmt.Errorf("failed to initialize agent %s: %w", step.Name, err)
		}
	}
	return nil
}

// Shutdown implements Workflow.Shutdown
func (w *basicWorkflow) Shutdown(ctx context.Context) error {
	// Cleanup all step agents
	for _, step := range w.steps {
		if err := step.Agent.Cleanup(ctx); err != nil {
			return fmt.Errorf("failed to cleanup agent %s: %w", step.Name, err)
		}
	}
	return nil
}

// =============================================================================
// WORKFLOW FACTORY REGISTRY
// =============================================================================

// WorkflowFactory creates a Workflow implementation based on WorkflowConfig
type WorkflowFactory func(*WorkflowConfig) (Workflow, error)

var (
	workflowFactory WorkflowFactory
	workflowMutex   sync.RWMutex
)

// SetWorkflowFactory allows plugins to register a custom Workflow factory
func SetWorkflowFactory(factory WorkflowFactory) {
	workflowMutex.Lock()
	defer workflowMutex.Unlock()
	workflowFactory = factory
}

// getWorkflowFactory returns the registered Workflow factory
func getWorkflowFactory() WorkflowFactory {
	workflowMutex.RLock()
	defer workflowMutex.RUnlock()
	return workflowFactory
}

// =============================================================================
// LOOP CONDITION BUILDERS
// =============================================================================

// Conditions provides convenience builders for common loop exit conditions
var Conditions = struct {
	OutputContains func(substring string) LoopConditionFunc
	OutputMatches  func(pattern string) LoopConditionFunc
	MaxTokens      func(maxTokens int) LoopConditionFunc
	Convergence    func(threshold float64) LoopConditionFunc
	And            func(conditions ...LoopConditionFunc) LoopConditionFunc
	Or             func(conditions ...LoopConditionFunc) LoopConditionFunc
	Not            func(condition LoopConditionFunc) LoopConditionFunc
	Custom         func(fn func(ctx context.Context, iteration int, lastResult *WorkflowResult) (bool, error)) LoopConditionFunc
}{
	// OutputContains returns a condition that stops when output contains the substring
	OutputContains: func(substring string) LoopConditionFunc {
		return func(ctx context.Context, iteration int, lastResult *WorkflowResult) (bool, error) {
			if lastResult == nil {
				return true, nil // Continue on first iteration
			}
			// Stop (return false) if substring is found
			found := false
			if lastResult.FinalOutput != "" {
				for i := 0; i < len(lastResult.FinalOutput)-len(substring)+1; i++ {
					if lastResult.FinalOutput[i:i+len(substring)] == substring {
						found = true
						break
					}
				}
			}
			return !found, nil // Continue if NOT found
		}
	},

	// OutputMatches returns a condition that stops when output matches a regex pattern
	OutputMatches: func(pattern string) LoopConditionFunc {
		return func(ctx context.Context, iteration int, lastResult *WorkflowResult) (bool, error) {
			if lastResult == nil {
				return true, nil
			}
			// Note: We avoid importing regexp to keep dependencies minimal
			// Users should use Custom() for complex pattern matching
			return true, fmt.Errorf("OutputMatches requires regexp import - use Conditions.Custom() instead")
		}
	},

	// MaxTokens returns a condition that stops when total tokens exceed threshold
	MaxTokens: func(maxTokens int) LoopConditionFunc {
		totalTokens := 0
		return func(ctx context.Context, iteration int, lastResult *WorkflowResult) (bool, error) {
			if lastResult != nil {
				totalTokens += lastResult.TotalTokens
			}
			return totalTokens < maxTokens, nil
		}
	},

	// Convergence returns a condition that stops when output change is below threshold
	// Threshold is the minimum ratio of change (0.0 to 1.0)
	Convergence: func(threshold float64) LoopConditionFunc {
		var previousOutput string
		return func(ctx context.Context, iteration int, lastResult *WorkflowResult) (bool, error) {
			if lastResult == nil {
				return true, nil
			}

			currentOutput := lastResult.FinalOutput
			if previousOutput == "" {
				previousOutput = currentOutput
				return true, nil
			}

			// Calculate simple edit distance ratio
			changes := 0
			maxLen := len(currentOutput)
			if len(previousOutput) > maxLen {
				maxLen = len(previousOutput)
			}

			// Count character differences
			for i := 0; i < maxLen; i++ {
				if i >= len(previousOutput) || i >= len(currentOutput) {
					changes++
				} else if previousOutput[i] != currentOutput[i] {
					changes++
				}
			}

			changeRatio := float64(changes) / float64(maxLen)
			previousOutput = currentOutput

			// Continue if change ratio is above threshold
			return changeRatio >= threshold, nil
		}
	},

	// And returns a condition that continues only if ALL conditions are true
	And: func(conditions ...LoopConditionFunc) LoopConditionFunc {
		return func(ctx context.Context, iteration int, lastResult *WorkflowResult) (bool, error) {
			for _, condition := range conditions {
				shouldContinue, err := condition(ctx, iteration, lastResult)
				if err != nil {
					return false, fmt.Errorf("AND condition failed: %w", err)
				}
				if !shouldContinue {
					return false, nil // Stop if any condition says stop
				}
			}
			return true, nil // Continue only if all say continue
		}
	},

	// Or returns a condition that continues if ANY condition is true
	Or: func(conditions ...LoopConditionFunc) LoopConditionFunc {
		return func(ctx context.Context, iteration int, lastResult *WorkflowResult) (bool, error) {
			for _, condition := range conditions {
				shouldContinue, err := condition(ctx, iteration, lastResult)
				if err != nil {
					return false, fmt.Errorf("OR condition failed: %w", err)
				}
				if shouldContinue {
					return true, nil // Continue if any condition says continue
				}
			}
			return false, nil // Stop only if all say stop
		}
	},

	// Not returns a condition that inverts the given condition
	Not: func(condition LoopConditionFunc) LoopConditionFunc {
		return func(ctx context.Context, iteration int, lastResult *WorkflowResult) (bool, error) {
			shouldContinue, err := condition(ctx, iteration, lastResult)
			if err != nil {
				return false, err
			}
			return !shouldContinue, nil
		}
	},

	// Custom wraps a custom function as a LoopConditionFunc
	Custom: func(fn func(ctx context.Context, iteration int, lastResult *WorkflowResult) (bool, error)) LoopConditionFunc {
		return LoopConditionFunc(fn)
	},
}

// =============================================================================
// UTILITY FUNCTIONS
// =============================================================================

// errToString converts an error to a string, returning empty string for nil
func errToString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// =============================================================================
// EXAMPLE USAGE AND DOCUMENTATION
// =============================================================================

/*
Example usage of the workflow system:

Sequential workflow:
	workflow, err := NewSequentialWorkflow(&WorkflowConfig{
		Timeout: 60 * time.Second,
	})

	// Add steps
	workflow.AddStep(WorkflowStep{
		Name:  "analyze",
		Agent: analyzerAgent,
	})
	workflow.AddStep(WorkflowStep{
		Name:  "summarize",
		Agent: summarizerAgent,
	})

	result, err := workflow.Run(ctx, "Initial input")

Parallel workflow:
	workflow, err := NewParallelWorkflow(&WorkflowConfig{
		Timeout: 30 * time.Second,
	})

	// All steps run concurrently
	workflow.AddStep(WorkflowStep{Name: "fact_check", Agent: factChecker})
	workflow.AddStep(WorkflowStep{Name: "sentiment", Agent: sentimentAnalyzer})
	workflow.AddStep(WorkflowStep{Name: "summarize", Agent: summarizer})

	result, err := workflow.Run(ctx, "Article content")

DAG workflow with dependencies:
	workflow, err := NewDAGWorkflow(&WorkflowConfig{
		Timeout: 120 * time.Second,
	})

	// Steps execute based on dependencies
	workflow.AddStep(WorkflowStep{
		Name:  "fetch_data",
		Agent: dataFetcher,
	})
	workflow.AddStep(WorkflowStep{
		Name:         "analyze",
		Agent:        analyzer,
		Dependencies: []string{"fetch_data"},
	})
	workflow.AddStep(WorkflowStep{
		Name:         "visualize",
		Agent:        visualizer,
		Dependencies: []string{"fetch_data"},
	})
	workflow.AddStep(WorkflowStep{
		Name:         "report",
		Agent:        reporter,
		Dependencies: []string{"analyze", "visualize"},
	})

	result, err := workflow.Run(ctx, "Generate report")

Loop workflow:
	workflow, err := NewLoopWorkflow(&WorkflowConfig{
		Timeout:       300 * time.Second,
		MaxIterations: 5,
	})

	workflow.AddStep(WorkflowStep{
		Name:  "research",
		Agent: researchAgent,
	})
	workflow.AddStep(WorkflowStep{
		Name:  "refine",
		Agent: refineAgent,
	})

	// Stop loop by setting context variable
	// Inside agent logic: context.Set("loop_continue", false)

	result, err := workflow.Run(ctx, "Research topic")

Workflow with shared memory:
	// Create shared memory
	memory, _ := NewMemory(&MemoryConfig{
		Provider: "memory",
	})

	workflow, _ := NewSequentialWorkflow(nil)
	workflow.SetMemory(memory)

	// Steps can now access shared memory
	workflow.AddStep(WorkflowStep{
		Name:  "collect",
		Agent: collectorAgent,
	})
	workflow.AddStep(WorkflowStep{
		Name:  "analyze",
		Agent: analyzerAgent, // Can query memory from previous step
	})

Conditional steps:
	workflow.AddStep(WorkflowStep{
		Name:  "optional_step",
		Agent: optionalAgent,
		Condition: func(ctx context.Context, wc *WorkflowContext) bool {
			// Only run if previous step succeeded
			if result, ok := wc.GetStepResult("previous_step"); ok {
				return result.Success
			}
			return false
		},
	})

Input transformation:
	workflow.AddStep(WorkflowStep{
		Name:  "processor",
		Agent: processorAgent,
		Transform: func(input string) string {
			// Modify input before passing to agent
			return "Process this: " + input
		},
	})

Accessing workflow results:
	result, err := workflow.Run(ctx, "input")
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Final output: %s\n", result.FinalOutput)
	fmt.Printf("Total duration: %v\n", result.Duration)
	fmt.Printf("Total tokens: %d\n", result.TotalTokens)
	fmt.Printf("Execution path: %v\n", result.ExecutionPath)

	// Access individual step results
	for _, stepResult := range result.StepResults {
		fmt.Printf("Step %s: %s (tokens: %d)\n",
			stepResult.StepName,
			stepResult.Output,
			stepResult.Tokens)
	}
*/

// =============================================================================
// TOML CONFIG LOADER
// =============================================================================

// LoadWorkflowFromTOML loads a workflow from a TOML configuration file
// This provides a convenient way to initialize workflows from config files
func LoadWorkflowFromTOML(configPath string) (Workflow, error) {
	// Check if file exists
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		return nil, fmt.Errorf("configuration file not found: %s", configPath)
	}

	// Read the file
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read configuration file %s: %w", configPath, err)
	}

	// Parse TOML into ProjectConfig which has workflow support
	var projectConfig ProjectConfig
	if err := toml.Unmarshal(data, &projectConfig); err != nil {
		return nil, fmt.Errorf("failed to parse TOML configuration: %w", err)
	}

	// Check if workflow config exists (mode should be set)
	if projectConfig.Workflow.Mode == "" {
		return nil, fmt.Errorf("no workflow configuration found in %s (workflow.mode must be set)", configPath)
	}

	// Create the workflow
	workflow, err := NewWorkflow(&projectConfig.Workflow)
	if err != nil {
		return nil, fmt.Errorf("failed to create workflow: %w", err)
	}

	// Build agents from agent_defs
	agentMap := make(map[string]Agent)
	for _, agentDef := range projectConfig.Workflow.AgentDefs {
		// Build agent using the builder API with options
		var opts []Option

		// Set system prompt
		if agentDef.SystemPrompt != "" {
			opts = append(opts, WithSystemPrompt(agentDef.SystemPrompt))
		}

		// Set LLM config if available
		if projectConfig.Workflow.LLM != nil {
			llmConfig := projectConfig.Workflow.LLM
			temperature := agentDef.Temperature
			if temperature == 0 {
				temperature = float64(llmConfig.Temperature)
			}
			maxTokens := agentDef.MaxTokens
			if maxTokens == 0 {
				maxTokens = llmConfig.MaxTokens
			}

			// Use a custom option to set the full LLM config including timeout and base URL
			opts = append(opts, func(c *Config) {
				c.LLM.Provider = llmConfig.Provider
				c.LLM.Model = llmConfig.Model
				c.LLM.Temperature = float32(temperature)
				c.LLM.MaxTokens = maxTokens
				c.LLM.BaseURL = llmConfig.BaseURL
				c.LLM.HTTPTimeout = llmConfig.HTTPTimeout
			})
		}

		// Create the agent using builder
		agent, err := NewChatAgent(agentDef.Name, opts...)
		if err != nil {
			return nil, fmt.Errorf("failed to create agent %s: %w", agentDef.Name, err)
		}

		agentMap[agentDef.Name] = agent
	}

	// Build steps from step_defs
	for _, stepDef := range projectConfig.Workflow.StepDefs {
		agent, ok := agentMap[stepDef.Agent]
		if !ok {
			return nil, fmt.Errorf("step %s references undefined agent %s", stepDef.Name, stepDef.Agent)
		}

		// Create workflow step
		step := WorkflowStep{
			Name:         stepDef.Name,
			Agent:        agent,
			Dependencies: stepDef.DependsOn,
		}

		// Add the step to the workflow
		if err := workflow.AddStep(step); err != nil {
			return nil, fmt.Errorf("failed to add step %s: %w", stepDef.Name, err)
		}
	}

	return workflow, nil
}
