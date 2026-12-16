package agenttest

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/agenticgokit/agenticgokit/v1beta"
)

// StoredEntry records a personal memory entry written to Memory.
type StoredEntry struct {
	Content     string
	ContentType string
	Source      string
	Metadata    map[string]interface{}
	SessionID   string
	Timestamp   time.Time
}

// RecordedQuery records a Query or SearchKnowledge call on Memory.
type RecordedQuery struct {
	Query     string
	Limit     int
	Threshold float32
	Knowledge bool
	SessionID string
	Timestamp time.Time
}

// RecordedMessage records a chat history message added via AddMessage.
type RecordedMessage struct {
	Role      string
	Content   string
	SessionID string
	Timestamp time.Time
}

type memoryEntry struct {
	StoredEntry
	shared bool
}

// Memory is a thread-safe, deterministic in-memory implementation of v1beta.Memory
// designed for fast, offline unit tests without chromem or embedding models.
type Memory struct {
	mu         sync.RWMutex
	entries    []memoryEntry
	storeLog   []StoredEntry
	documents  []v1beta.Document
	messages   []RecordedMessage
	queries    []RecordedQuery
	storeErr   error
	queryErr   error
	sessionSeq uint64
	docSeq     uint64
	closed     bool
}

var _ v1beta.Memory = (*Memory)(nil)

// NewMemory creates a new empty fake Memory instance.
func NewMemory() *Memory {
	return &Memory{}
}

// Seed pre-populates shared memory entries for retrieval without recording
// them in the Stores() call log. It returns m for fluent chaining.
func (m *Memory) Seed(contents ...string) *Memory {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for _, content := range contents {
		entry := StoredEntry{
			Content:     content,
			ContentType: "text",
			Source:      "seed",
			Timestamp:   now,
		}
		m.entries = append(m.entries, memoryEntry{StoredEntry: entry, shared: true})
	}
	return m
}

// SeedDocument pre-populates a knowledge document for RAG retrieval.
// It returns m for fluent chaining.
func (m *Memory) SeedDocument(doc v1beta.Document) *Memory {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.documents = append(m.documents, m.prepareDocumentLocked(doc))
	return m
}

// FailStore configures Store and IngestDocument/IngestDocuments to return err.
// Pass nil to clear the injected error.
func (m *Memory) FailStore(err error) *Memory {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.storeErr = err
	return m
}

// FailQuery configures Query, SearchKnowledge, and BuildContext to return err.
// Pass nil to clear the injected error.
func (m *Memory) FailQuery(err error) *Memory {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queryErr = err
	return m
}

// Option returns a v1beta.MemoryOption that injects this Memory instance into a
// v1beta.Builder via WithMemory(mem.Option()).
func (m *Memory) Option() v1beta.MemoryOption {
	return v1beta.WithMemoryInstance(m)
}

// Reset clears all stored entries, documents, messages, query logs, and injected errors.
func (m *Memory) Reset() *Memory {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = nil
	m.storeLog = nil
	m.documents = nil
	m.messages = nil
	m.queries = nil
	m.storeErr = nil
	m.queryErr = nil
	m.closed = false
	return m
}

// Store implements v1beta.Memory.
func (m *Memory) Store(ctx context.Context, content string, opts ...v1beta.StoreOption) error {
	cfg := &v1beta.StoreConfig{
		ContentType: "text",
		Source:      "agent",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.storeErr != nil {
		return m.storeErr
	}

	entry := StoredEntry{
		Content:     content,
		ContentType: cfg.ContentType,
		Source:      cfg.Source,
		Metadata:    cloneMap(cfg.Metadata),
		SessionID:   sessionIDFromContext(ctx),
		Timestamp:   time.Now(),
	}
	m.entries = append(m.entries, memoryEntry{StoredEntry: entry})
	m.storeLog = append(m.storeLog, entry)
	return nil
}

// Query implements v1beta.Memory with deterministic case-insensitive matching.
func (m *Memory) Query(ctx context.Context, query string, opts ...v1beta.QueryOption) ([]v1beta.MemoryResult, error) {
	cfg := &v1beta.QueryConfig{
		Limit: 10,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	sessionID := sessionIDFromContext(ctx)
	m.queries = append(m.queries, RecordedQuery{
		Query:     query,
		Limit:     cfg.Limit,
		Threshold: cfg.ScoreThreshold,
		Knowledge: false,
		SessionID: sessionID,
		Timestamp: time.Now(),
	})

	if m.queryErr != nil {
		return nil, m.queryErr
	}

	return m.searchEntriesLocked(sessionID, query, cfg.Limit, cfg.ScoreThreshold), nil
}

// NewSession implements v1beta.Memory.
func (m *Memory) NewSession() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessionSeq++
	return fmt.Sprintf("agenttest-session-%d", m.sessionSeq)
}

// SetSession implements v1beta.Memory.
func (m *Memory) SetSession(ctx context.Context, sessionID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, "session_id", sessionID)
}

// IngestDocument implements v1beta.Memory.
func (m *Memory) IngestDocument(ctx context.Context, doc v1beta.Document) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.storeErr != nil {
		return m.storeErr
	}
	m.documents = append(m.documents, m.prepareDocumentLocked(doc))
	return nil
}

// IngestDocuments implements v1beta.Memory.
func (m *Memory) IngestDocuments(ctx context.Context, docs []v1beta.Document) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.storeErr != nil {
		return m.storeErr
	}
	for _, doc := range docs {
		m.documents = append(m.documents, m.prepareDocumentLocked(doc))
	}
	return nil
}

// SearchKnowledge implements v1beta.Memory with deterministic case-insensitive matching.
func (m *Memory) SearchKnowledge(ctx context.Context, query string, opts ...v1beta.QueryOption) ([]v1beta.MemoryResult, error) {
	cfg := &v1beta.QueryConfig{
		Limit: 10,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.queries = append(m.queries, RecordedQuery{
		Query:     query,
		Limit:     cfg.Limit,
		Threshold: cfg.ScoreThreshold,
		Knowledge: true,
		SessionID: sessionIDFromContext(ctx),
		Timestamp: time.Now(),
	})

	if m.queryErr != nil {
		return nil, m.queryErr
	}

	return m.searchDocumentsLocked(query, cfg.Limit, cfg.ScoreThreshold), nil
}

// BuildContext implements v1beta.Memory.
func (m *Memory) BuildContext(ctx context.Context, query string, opts ...v1beta.ContextOption) (*v1beta.RAGContext, error) {
	cfg := &v1beta.ContextConfig{
		MaxTokens:       2000,
		PersonalWeight:  0.3,
		KnowledgeWeight: 0.7,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	sessionID := sessionIDFromContext(ctx)
	m.queries = append(m.queries, RecordedQuery{
		Query:     query,
		Limit:     10,
		SessionID: sessionID,
		Timestamp: time.Now(),
	})

	if m.queryErr != nil {
		return nil, m.queryErr
	}

	personal := m.searchEntriesLocked(sessionID, query, 10, 0)
	knowledge := m.searchDocumentsLocked(query, 10, 0)

	msgs := m.sessionMessagesLocked(sessionID)
	history := make([]string, len(msgs))
	for i, msg := range msgs {
		history[i] = fmt.Sprintf("%s: %s", msg.Role, msg.Content)
	}

	var sources []string
	seenSources := make(map[string]struct{})
	totalChars := 0
	for _, r := range personal {
		totalChars += len(r.Content)
		if r.Source != "" {
			if _, seen := seenSources[r.Source]; !seen {
				seenSources[r.Source] = struct{}{}
				sources = append(sources, r.Source)
			}
		}
	}
	for _, r := range knowledge {
		totalChars += len(r.Content)
		if r.Source != "" {
			if _, seen := seenSources[r.Source]; !seen {
				seenSources[r.Source] = struct{}{}
				sources = append(sources, r.Source)
			}
		}
	}

	return &v1beta.RAGContext{
		PersonalMemory:    personal,
		KnowledgeBase:     knowledge,
		ChatHistory:       history,
		TotalTokens:       (totalChars + 3) / 4,
		SourceAttribution: sources,
	}, nil
}

// AddMessage implements v1beta.Memory.
func (m *Memory) AddMessage(ctx context.Context, role, content string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.messages = append(m.messages, RecordedMessage{
		Role:      role,
		Content:   content,
		SessionID: sessionIDFromContext(ctx),
		Timestamp: time.Now(),
	})
	return nil
}

// GetHistory returns the most recent chat messages stored via AddMessage.
func (m *Memory) GetHistory(ctx context.Context, limit ...int) ([]v1beta.SessionMessage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	msgs := m.sessionMessagesLocked(sessionIDFromContext(ctx))
	if len(limit) > 0 && limit[0] > 0 && len(msgs) > limit[0] {
		msgs = msgs[len(msgs)-limit[0]:]
	}

	out := make([]v1beta.SessionMessage, len(msgs))
	for i, msg := range msgs {
		out[i] = v1beta.SessionMessage{
			Role:      msg.Role,
			Content:   msg.Content,
			Timestamp: msg.Timestamp,
		}
	}
	return out, nil
}

// Close marks the memory instance as closed while preserving recorded logs for test assertions.
func (m *Memory) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}

// Stores returns a copy of all entries written via Store().
func (m *Memory) Stores() []StoredEntry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]StoredEntry, len(m.storeLog))
	for i, e := range m.storeLog {
		e.Metadata = cloneMap(e.Metadata)
		out[i] = e
	}
	return out
}

// Queries returns a copy of all Query, SearchKnowledge, and BuildContext calls.
func (m *Memory) Queries() []RecordedQuery {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]RecordedQuery, len(m.queries))
	copy(out, m.queries)
	return out
}

// Messages returns a copy of all chat messages recorded via AddMessage().
func (m *Memory) Messages() []RecordedMessage {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]RecordedMessage, len(m.messages))
	copy(out, m.messages)
	return out
}

// Documents returns a copy of all documents seeded or ingested into Memory.
func (m *Memory) Documents() []v1beta.Document {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]v1beta.Document, len(m.documents))
	for i, doc := range m.documents {
		doc.Metadata = cloneMap(doc.Metadata)
		out[i] = doc
	}
	return out
}

// AssertStored fails the test if no entry written via Store() contains substr.
func (m *Memory) AssertStored(t testing.TB, substr string) {
	t.Helper()
	stores := m.Stores()
	for _, e := range stores {
		if strings.Contains(e.Content, substr) {
			return
		}
	}
	contents := make([]string, len(stores))
	for i, e := range stores {
		contents[i] = e.Content
	}
	t.Errorf("agenttest.Memory: expected a Store() entry containing %q, got %q", substr, contents)
}

// AssertQueried fails the test if no recorded query contains substr.
func (m *Memory) AssertQueried(t testing.TB, substr string) {
	t.Helper()
	queries := m.Queries()
	for _, q := range queries {
		if strings.Contains(q.Query, substr) {
			return
		}
	}
	qs := make([]string, len(queries))
	for i, q := range queries {
		qs[i] = q.Query
	}
	t.Errorf("agenttest.Memory: expected a query containing %q, got %q", substr, qs)
}

func (m *Memory) prepareDocumentLocked(doc v1beta.Document) v1beta.Document {
	if doc.ID == "" {
		m.docSeq++
		doc.ID = fmt.Sprintf("doc-%d", m.docSeq)
	}
	doc.Metadata = cloneMap(doc.Metadata)
	return doc
}

func (m *Memory) sessionMessagesLocked(sessionID string) []RecordedMessage {
	var msgs []RecordedMessage
	for _, msg := range m.messages {
		if msg.SessionID == sessionID {
			msgs = append(msgs, msg)
		}
	}
	return msgs
}

func (m *Memory) searchEntriesLocked(sessionID, query string, limit int, threshold float32) []v1beta.MemoryResult {
	var results []v1beta.MemoryResult
	for _, e := range m.entries {
		if !e.shared && e.SessionID != sessionID {
			continue
		}
		score := matchScore(e.Content, query)
		if score <= 0 || score < threshold {
			continue
		}
		results = append(results, v1beta.MemoryResult{
			Content:   e.Content,
			Score:     score,
			Source:    e.Source,
			Metadata:  cloneMap(e.Metadata),
			Timestamp: e.Timestamp,
		})
	}
	sort.SliceStable(results, func(i, j int) bool {
		return results[i].Score > results[j].Score
	})
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	return results
}

func (m *Memory) searchDocumentsLocked(query string, limit int, threshold float32) []v1beta.MemoryResult {
	var results []v1beta.MemoryResult
	for _, doc := range m.documents {
		searchable := doc.Content
		if doc.Title != "" {
			searchable = doc.Title + " " + doc.Content
		}
		score := matchScore(searchable, query)
		if score <= 0 || score < threshold {
			continue
		}
		results = append(results, v1beta.MemoryResult{
			Content:  doc.Content,
			Score:    score,
			Source:   doc.Source,
			Metadata: cloneMap(doc.Metadata),
		})
	}
	sort.SliceStable(results, func(i, j int) bool {
		return results[i].Score > results[j].Score
	})
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	return results
}

func matchScore(text, query string) float32 {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return 1.0
	}
	t := strings.ToLower(text)
	if t == "" {
		return 0
	}
	if t == q {
		return 1.0
	}
	if strings.Contains(t, q) {
		return 0.9
	}

	rawWords := strings.FieldsFunc(q, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(rawWords) == 0 {
		return 0
	}

	words := make([]string, 0, len(rawWords))
	for _, w := range rawWords {
		if len(w) >= 3 {
			words = append(words, w)
		}
	}
	if len(words) == 0 {
		words = rawWords
	}

	matched := 0
	for _, w := range words {
		if strings.Contains(t, w) {
			matched++
		}
	}
	if matched == 0 {
		return 0
	}
	return 0.3 + 0.5*(float32(matched)/float32(len(words)))
}

func sessionIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if id, ok := ctx.Value("session_id").(string); ok {
		return id
	}
	return ""
}
