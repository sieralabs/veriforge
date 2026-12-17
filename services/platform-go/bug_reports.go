package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	bugReportVersion                = 1
	bugReportStatusReceived         = "received"
	bugReportIDPrefix               = "bug-"
	defaultBugReportsDir            = "/var/lib/veriforge/bug-reports"
	maxBugReportBodyBytes     int64 = 64 << 10 // 64 KiB
	maxBugReportRecordSize          = 128 << 10
	defaultBugReportsMaxBytes       = int64(64 << 20) // 64 MiB
	maxBugReportFiles               = 10000

	maxBugReportTitleChars       = 200
	maxBugReportDescriptionChars = 10000
	maxBugReportReviewIDChars    = 128
	maxBugReportRepoChars        = 256
	maxBugReportURLChars         = 2048
	maxBugReportContactChars     = 256
)

var (
	bugReportIDPattern   = regexp.MustCompile(`^bug-[0-9a-f]{24}$`)
	bugReportFilePattern = regexp.MustCompile(`^bug-[0-9a-f]{24}\.json$`)
)

type bugReportRequest struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Category    string `json:"category,omitempty"`
	ReviewID    string `json:"review_id,omitempty"`
	Repo        string `json:"repo,omitempty"`
	URL         string `json:"url,omitempty"`
	Contact     string `json:"contact,omitempty"`
}

type bugReportRecord struct {
	Version     int       `json:"version"`
	ID          string    `json:"id"`
	Status      string    `json:"status"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Category    string    `json:"category"`
	ReviewID    string    `json:"review_id,omitempty"`
	Repo        string    `json:"repo,omitempty"`
	URL         string    `json:"url,omitempty"`
	Contact     string    `json:"contact,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type bugReportResponse struct {
	ID          string         `json:"id"`
	Status      string         `json:"status"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Category    string         `json:"category"`
	ReviewID    string         `json:"review_id,omitempty"`
	Repo        string         `json:"repo,omitempty"`
	URL         string         `json:"url,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	RateLimit   openRateStatus `json:"rate_limit"`
}

type bugReportStore struct {
	dir           string
	maxTotalBytes int64
	maxFiles      int
	mu            sync.Mutex
}

type bugReportService struct {
	openReviews *openReviewService
	store       *bugReportStore
	now         func() time.Time
}

func bugReportsDirFromEnv() string {
	if dir := strings.TrimSpace(os.Getenv("VERIFORGE_BUG_REPORTS_DIR")); dir != "" {
		return dir
	}
	return defaultBugReportsDir
}

func bugReportsMaxBytesFromEnv() int64 {
	raw := strings.TrimSpace(os.Getenv("VERIFORGE_BUG_REPORTS_MAX_BYTES"))
	if raw == "" {
		return defaultBugReportsMaxBytes
	}
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed < maxBugReportRecordSize {
		log.Printf("veriforge platform: invalid VERIFORGE_BUG_REPORTS_MAX_BYTES; using %d", defaultBugReportsMaxBytes)
		return defaultBugReportsMaxBytes
	}
	return parsed
}

func newBugReportStore(dir string, maxTotalBytes int64, maxFiles int) *bugReportStore {
	if maxTotalBytes < maxBugReportRecordSize {
		maxTotalBytes = defaultBugReportsMaxBytes
	}
	if maxFiles < 1 {
		maxFiles = maxBugReportFiles
	}
	return &bugReportStore{
		dir:           filepath.Clean(strings.TrimSpace(dir)),
		maxTotalBytes: maxTotalBytes,
		maxFiles:      maxFiles,
	}
}

func newBugReportService(openReviews *openReviewService) *bugReportService {
	return &bugReportService{
		openReviews: openReviews,
		store:       newBugReportStore(bugReportsDirFromEnv(), bugReportsMaxBytesFromEnv(), maxBugReportFiles),
		now:         func() time.Time { return time.Now().UTC() },
	}
}

func generateBugReportID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return bugReportIDPrefix + hex.EncodeToString(raw[:]), nil
}

func validBugReportCategory(category string) bool {
	switch category {
	case "missed-bug", "false-positive", "product-bug", "other":
		return true
	default:
		return false
	}
}

func validateBugReportRequest(req bugReportRequest) (bugReportRequest, error) {
	if strings.ContainsRune(req.Title, '\x00') {
		return bugReportRequest{}, errors.New("title must not contain NUL bytes")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return bugReportRequest{}, errors.New("title is required")
	}
	if utf8.RuneCountInString(title) > maxBugReportTitleChars {
		return bugReportRequest{}, fmt.Errorf("title must be at most %d characters", maxBugReportTitleChars)
	}

	if strings.ContainsRune(req.Description, '\x00') {
		return bugReportRequest{}, errors.New("description must not contain NUL bytes")
	}
	description := strings.TrimSpace(req.Description)
	if description == "" {
		return bugReportRequest{}, errors.New("description is required")
	}
	if utf8.RuneCountInString(description) > maxBugReportDescriptionChars {
		return bugReportRequest{}, fmt.Errorf("description must be at most %d characters", maxBugReportDescriptionChars)
	}

	if strings.ContainsRune(req.Category, '\x00') {
		return bugReportRequest{}, errors.New("category must not contain NUL bytes")
	}
	category := strings.TrimSpace(req.Category)
	if category == "" {
		category = "other"
	} else if !validBugReportCategory(category) {
		return bugReportRequest{}, errors.New("category must be one of missed-bug, false-positive, product-bug, or other")
	}

	if strings.ContainsRune(req.ReviewID, '\x00') {
		return bugReportRequest{}, errors.New("review_id must not contain NUL bytes")
	}
	reviewID := strings.TrimSpace(req.ReviewID)
	if utf8.RuneCountInString(reviewID) > maxBugReportReviewIDChars {
		return bugReportRequest{}, fmt.Errorf("review_id must be at most %d characters", maxBugReportReviewIDChars)
	}

	if strings.ContainsRune(req.Repo, '\x00') {
		return bugReportRequest{}, errors.New("repo must not contain NUL bytes")
	}
	repo := strings.TrimSpace(req.Repo)
	if utf8.RuneCountInString(repo) > maxBugReportRepoChars {
		return bugReportRequest{}, fmt.Errorf("repo must be at most %d characters", maxBugReportRepoChars)
	}

	if strings.ContainsRune(req.URL, '\x00') {
		return bugReportRequest{}, errors.New("url must not contain NUL bytes")
	}
	reportURL := strings.TrimSpace(req.URL)
	if utf8.RuneCountInString(reportURL) > maxBugReportURLChars {
		return bugReportRequest{}, fmt.Errorf("url must be at most %d characters", maxBugReportURLChars)
	}
	if reportURL != "" {
		parsed, err := url.Parse(reportURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return bugReportRequest{}, errors.New("url must be a valid http or https URL")
		}
		if parsed.User != nil {
			return bugReportRequest{}, errors.New("url must not include credentials")
		}
	}

	if strings.ContainsRune(req.Contact, '\x00') {
		return bugReportRequest{}, errors.New("contact must not contain NUL bytes")
	}
	contact := strings.TrimSpace(req.Contact)
	if utf8.RuneCountInString(contact) > maxBugReportContactChars {
		return bugReportRequest{}, fmt.Errorf("contact must be at most %d characters", maxBugReportContactChars)
	}

	return bugReportRequest{
		Title:       title,
		Description: description,
		Category:    category,
		ReviewID:    reviewID,
		Repo:        repo,
		URL:         reportURL,
		Contact:     contact,
	}, nil
}

func decodeBugReportRequest(w http.ResponseWriter, r *http.Request) (bugReportRequest, error) {
	var req bugReportRequest
	if r.ContentLength > maxBugReportBodyBytes {
		return req, &http.MaxBytesError{Limit: maxBugReportBodyBytes}
	}
	body := bufio.NewReader(http.MaxBytesReader(w, r.Body, maxBugReportBodyBytes))
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return req, err
	}
	if err := rejectTrailingJSON(decoder.Buffered(), body); err != nil {
		return req, err
	}
	return validateBugReportRequest(req)
}

func (s *bugReportStore) recordPath(id string) (string, error) {
	if !bugReportIDPattern.MatchString(id) {
		return "", errors.New("invalid bug report id")
	}
	return filepath.Join(s.dir, id+".json"), nil
}

func (s *bugReportStore) save(record bugReportRecord) error {
	if s == nil || s.dir == "" || s.dir == "." {
		return errors.New("bug report storage directory is not configured")
	}
	path, err := s.recordPath(record.ID)
	if err != nil {
		return err
	}
	body, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	if len(body) > maxBugReportRecordSize {
		return errors.New("bug report record exceeds maximum size")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create bug reports directory: %w", err)
	}
	if err := os.Chmod(s.dir, 0o700); err != nil {
		return fmt.Errorf("protect bug reports directory: %w", err)
	}
	if err := writeBugReportBytesAtomic(path, body); err != nil {
		return err
	}
	if err := s.enforceQuotaLocked(record.ID); err != nil {
		log.Printf("veriforge platform: could not enforce bug report storage quota: %s", sanitizeForLog(err.Error()))
	}
	return nil
}

func (s *bugReportStore) load(id string) (bugReportRecord, bool, error) {
	if s == nil || s.dir == "" || s.dir == "." {
		return bugReportRecord{}, false, nil
	}
	path, err := s.recordPath(id)
	if err != nil {
		return bugReportRecord{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return bugReportRecord{}, false, nil
	}
	if err != nil {
		return bugReportRecord{}, false, err
	}
	if len(body) > maxBugReportRecordSize {
		return bugReportRecord{}, false, errors.New("bug report record exceeds maximum size")
	}
	var record bugReportRecord
	if err := json.Unmarshal(body, &record); err != nil {
		return bugReportRecord{}, false, err
	}
	if record.ID != id || record.Version != bugReportVersion {
		return bugReportRecord{}, false, errors.New("bug report record identity is invalid")
	}
	return record, true, nil
}

type bugReportFileInfo struct {
	id      string
	path    string
	size    int64
	modTime time.Time
}

func (s *bugReportStore) enforceQuotaLocked(keepID string) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	files := make([]bugReportFileInfo, 0, len(entries))
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || !bugReportFilePattern.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		files = append(files, bugReportFileInfo{
			id:      id,
			path:    filepath.Join(s.dir, entry.Name()),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		total += info.Size()
	}
	if total <= s.maxTotalBytes && len(files) <= s.maxFiles {
		return nil
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].modTime.Equal(files[j].modTime) {
			return files[i].path < files[j].path
		}
		return files[i].modTime.Before(files[j].modTime)
	})
	removed := false
	remaining := len(files)
	for _, file := range files {
		if total <= s.maxTotalBytes && remaining <= s.maxFiles {
			break
		}
		if file.id == keepID {
			continue
		}
		if err := os.Remove(file.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("evict bug report: %w", err)
		}
		total -= file.size
		remaining--
		removed = true
	}
	if removed {
		return syncDirectory(s.dir)
	}
	return nil
}

func writeBugReportBytesAtomic(path string, body []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".bug-report-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(body); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func bugReportResponseFor(record bugReportRecord, rate openRateStatus) bugReportResponse {
	return bugReportResponse{
		ID:          record.ID,
		Status:      record.Status,
		Title:       record.Title,
		Description: record.Description,
		Category:    record.Category,
		ReviewID:    record.ReviewID,
		Repo:        record.Repo,
		URL:         record.URL,
		CreatedAt:   record.CreatedAt,
		RateLimit:   rate,
	}
}

func (s *bugReportService) submitHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		trustForwarded := trustForwardedHeaders()
		ip, loopbackProxy := clientIPAndLoopbackProxy(r, trustForwarded)
		untrusted := hasUntrustedForwardedHeaders(r, trustForwarded)
		allowed, rate, retryAfter, charge := s.openReviews.admissionRate(ip, loopbackProxy, untrusted)
		setRateHeaders(w, rate)
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
			writeError(w, http.StatusTooManyRequests, "rate_limited", "open bug report rate limit exceeded for this IP")
			return
		}

		req, err := decodeBugReportRequest(w, r)
		if err != nil {
			var maxBytesError *http.MaxBytesError
			if errors.As(err, &maxBytesError) {
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "bug report body exceeds the maximum size")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_bug_report", err.Error())
			return
		}

		id, err := generateBugReportID()
		if err != nil {
			s.openReviews.limiter.refund(ip, charge)
			setRateHeaders(w, s.openReviews.statusRate(ip, loopbackProxy, untrusted))
			writeError(w, http.StatusInternalServerError, "bug_report_unavailable", "could not allocate bug report id")
			return
		}

		record := bugReportRecord{
			Version:     bugReportVersion,
			ID:          id,
			Status:      bugReportStatusReceived,
			Title:       req.Title,
			Description: req.Description,
			Category:    req.Category,
			ReviewID:    req.ReviewID,
			Repo:        req.Repo,
			URL:         req.URL,
			Contact:     req.Contact,
			CreatedAt:   s.now().UTC(),
		}
		if err := s.store.save(record); err != nil {
			s.openReviews.limiter.refund(ip, charge)
			setRateHeaders(w, s.openReviews.statusRate(ip, loopbackProxy, untrusted))
			log.Printf("veriforge platform: could not persist bug report %s: %s", sanitizeForLog(id), sanitizeForLog(err.Error()))
			writeError(w, http.StatusServiceUnavailable, "bug_report_unavailable", "bug report could not be saved")
			return
		}

		w.Header().Set("Location", "/v1/open/bug-reports/"+record.ID)
		writeJSON(w, http.StatusCreated, bugReportResponseFor(record, rate))
	}
}

func (s *bugReportService) getHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !bugReportIDPattern.MatchString(id) {
			writeError(w, http.StatusNotFound, "bug_report_not_found", "bug report not found")
			return
		}
		record, exists, err := s.store.load(id)
		if err != nil {
			log.Printf("veriforge platform: could not read bug report %s: %s", sanitizeForLog(id), sanitizeForLog(err.Error()))
			writeError(w, http.StatusServiceUnavailable, "bug_report_unavailable", "bug report could not be read")
			return
		}
		if !exists {
			writeError(w, http.StatusNotFound, "bug_report_not_found", "bug report not found")
			return
		}

		trustForwarded := trustForwardedHeaders()
		ip, loopbackProxy := clientIPAndLoopbackProxy(r, trustForwarded)
		rate := s.openReviews.statusRate(ip, loopbackProxy, hasUntrustedForwardedHeaders(r, trustForwarded))
		setRateHeaders(w, rate)
		writeJSON(w, http.StatusOK, bugReportResponseFor(record, rate))
	}
}
