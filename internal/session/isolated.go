package session

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/streambridge/streambridge/internal/input"
	"github.com/streambridge/streambridge/internal/media"
	"github.com/streambridge/streambridge/internal/media/transcoder"
)

const isolatedStopTimeout = 10 * time.Second

// isolatedKey 独立流的幂等键。sourceURL 与 clientID 分别保存,不通过拼接产生歧义。
type isolatedKey struct {
	sourceURL string
	clientID  string
}

// ErrIsolatedStreamNotFound 独立流不存在或已停止。
var ErrIsolatedStreamNotFound = errors.New("独立流不存在或已停止")

// StreamKindMismatchError 表示调用方把独立流与共享流用错了接口。
type StreamKindMismatchError struct {
	StreamID       string
	ActualIsolated bool
}

func (e *StreamKindMismatchError) Error() string {
	if e.ActualIsolated {
		return fmt.Sprintf("流 %s 是独立流, 请使用 /api/stop-isolated 停止", e.StreamID)
	}
	return fmt.Sprintf("流 %s 是共享流, 请使用 /api/stop 停止", e.StreamID)
}

// ValidateClientID 校验独立流客户端标识。
// clientId 必填、必须是合法 UTF-8、不超过 128 个字符、不能为纯空白或包含控制字符。
func ValidateClientID(clientID string) error {
	if clientID == "" {
		return fmt.Errorf("缺少 clientId 参数")
	}
	if !utf8.ValidString(clientID) {
		return fmt.Errorf("clientId 必须是合法 UTF-8")
	}
	if utf8.RuneCountInString(clientID) > 128 {
		return fmt.Errorf("clientId 过长, 最多 128 个字符")
	}
	if strings.TrimSpace(clientID) == "" {
		return fmt.Errorf("clientId 不能为空白")
	}
	for _, r := range clientID {
		if unicode.IsControl(r) {
			return fmt.Errorf("clientId 不能包含控制字符")
		}
	}
	return nil
}

// PlayIsolated 启动或复用一条独立流。
// 幂等键为 (sourceURL, clientID); 不同 clientID 即使 sourceURL 相同也各自创建独立会话。
func (m *Manager) PlayIsolated(sourceURL, clientID string) (*Session, bool, error) {
	if err := ValidateClientID(clientID); err != nil {
		return nil, false, err
	}

	key := isolatedKey{sourceURL: sourceURL, clientID: clientID}
	m.isoMu.Lock()
	defer m.isoMu.Unlock()

	if sess, ok := m.isolatedByKey[key]; ok {
		return sess, false, nil
	}
	if err := m.reserveStreamSlot(true); err != nil {
		return nil, false, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	src := m.newSource(sourceURL)
	frameCh, err := src.Start(ctx, sourceURL)
	if err != nil {
		cancel()
		m.releaseReservedSlot(true)
		return nil, false, fmt.Errorf("启动输入源失败: %w", err)
	}

	id := generateIsolatedStreamID()
	for {
		if _, exists := m.isolatedSessions[id]; !exists {
			break
		}
		id = generateIsolatedStreamID()
	}

	sess := &Session{
		ID:          id,
		Source:      src,
		SourceURL:   sourceURL,
		mgr:         m,
		createdAt:   time.Now(),
		cancel:      cancel,
		subscribers: make(map[chan *media.Frame]struct{}),
		isolated:    true,
		clientID:    clientID,
		done:        make(chan struct{}),
	}
	video, audio := src.Tracks()
	sess.videoTrack = video
	sess.audioTrack = audio

	// 独立流沿用与共享流相同的 H265→H264 转码策略。
	if video != nil && video.Codec == media.CodecH265 && m.cfg.Performance.EnableH265Transcode {
		if !transcoder.IsAvailable() {
			log.Printf("[Session] H265 独立流需要转码,但 ffmpeg 未安装,将透传 H265: %s", sourceURL)
		} else {
			tc := transcoder.New(video)
			if err := tc.Start(); err != nil {
				log.Printf("[Session] 独立流转码器启动失败,将透传 H265: %v", err)
			} else {
				sess.transcoder = tc
				sess.isTranscoded = true
				sess.videoTrack = tc.VideoTrack()
				log.Printf("[Session] H265→H264 独立流转码已启用: %s (clientId=%s)", sourceURL, clientID)
			}
		}
	}

	m.isolatedSessions[sess.ID] = sess
	m.isolatedByKey[key] = sess
	m.commitStreamSlot(true)

	go sess.dispatch(ctx, frameCh)
	return sess, true, nil
}

// StopIsolated 仅停止指定独立流，并等待分发循环/转码进程完成清理。
func (m *Manager) StopIsolated(streamID string) error {
	m.isoMu.Lock()
	sess, ok := m.isolatedSessions[streamID]
	if !ok {
		m.isoMu.Unlock()
		if m.sharedExists(streamID) {
			return &StreamKindMismatchError{StreamID: streamID, ActualIsolated: false}
		}
		return fmt.Errorf("%w: %s", ErrIsolatedStreamNotFound, streamID)
	}
	delete(m.isolatedSessions, streamID)
	for key, s := range m.isolatedByKey {
		if s == sess {
			delete(m.isolatedByKey, key)
			break
		}
	}
	m.isoMu.Unlock()
	m.releaseActiveSlot(true)

	sess.cancel()
	_ = sess.Source.Stop()
	sess.closeSubscribers()

	select {
	case <-sess.done:
		return nil
	case <-time.After(isolatedStopTimeout):
		return fmt.Errorf("独立流 %s 已从管理器移除, 但后台资源清理超过 %s", streamID, isolatedStopTimeout)
	}
}

func generateIsolatedStreamID() string {
	return "iso_" + uuid.New().String()
}

func (m *Manager) reserveStreamSlot(isolated bool) error {
	m.limitMu.Lock()
	defer m.limitMu.Unlock()

	if m.activeTotal+m.pendingTotal >= m.cfg.Performance.MaxStreams {
		return fmt.Errorf("已达最大流数上限: %d", m.cfg.Performance.MaxStreams)
	}
	if isolated && m.cfg.Performance.MaxIsolatedStreams > 0 &&
		m.activeIsolated+m.pendingIsolated >= m.cfg.Performance.MaxIsolatedStreams {
		return fmt.Errorf("已达最大独立流数上限: %d", m.cfg.Performance.MaxIsolatedStreams)
	}

	m.pendingTotal++
	if isolated {
		m.pendingIsolated++
	}
	return nil
}

func (m *Manager) commitStreamSlot(isolated bool) {
	m.limitMu.Lock()
	defer m.limitMu.Unlock()
	m.pendingTotal--
	m.activeTotal++
	if isolated {
		m.pendingIsolated--
		m.activeIsolated++
	}
}

func (m *Manager) releaseReservedSlot(isolated bool) {
	m.limitMu.Lock()
	defer m.limitMu.Unlock()
	m.pendingTotal--
	if isolated {
		m.pendingIsolated--
	}
}

func (m *Manager) releaseActiveSlot(isolated bool) {
	m.limitMu.Lock()
	defer m.limitMu.Unlock()
	m.activeTotal--
	if isolated {
		m.activeIsolated--
	}
}

func (m *Manager) newSource(sourceURL string) input.Source {
	m.sourceFactoryMu.RLock()
	factory := m.sourceFactory
	m.sourceFactoryMu.RUnlock()
	if factory == nil {
		return input.ParseURL(sourceURL)
	}
	return factory(sourceURL)
}

// SetSourceFactory 替换输入源工厂(主要用于测试和嵌入式协议扩展)。
// 传 nil 恢复默认的 input.ParseURL，不改变共享流与独立流的选择逻辑。
func (m *Manager) SetSourceFactory(factory func(string) input.Source) {
	m.sourceFactoryMu.Lock()
	m.sourceFactory = factory
	m.sourceFactoryMu.Unlock()
}

func (m *Manager) sharedExists(streamID string) bool {
	m.mu.RLock()
	_, ok := m.sessions[streamID]
	m.mu.RUnlock()
	return ok
}

func (m *Manager) isolatedExists(streamID string) bool {
	m.isoMu.RLock()
	_, ok := m.isolatedSessions[streamID]
	m.isoMu.RUnlock()
	return ok
}
