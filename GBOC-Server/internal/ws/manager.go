// Package ws cuida das conexões WebSocket dos agentes e dos painéis.
package ws

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	writeWait    = 15 * time.Second
	pingInterval = 30 * time.Second
	readWait     = 95 * time.Second // três pings sem resposta
	agentLimit   = 64 << 20         // full_sync com inventário
	browserLimit = 4 << 10
)

// ErrNotConnected: o agente não tem WebSocket aberto.
var ErrNotConnected = errors.New("agente não conectado ao Server por WebSocket")

// Conn é uma conexão. O gorilla/websocket só aceita um escritor por vez, daí o mutex.
type Conn struct {
	c    *websocket.Conn
	mu   sync.Mutex
	done chan struct{}
	once sync.Once
}

func newConn(c *websocket.Conn, limit int64) *Conn {
	k := &Conn{c: c, done: make(chan struct{})}
	c.SetReadLimit(limit)
	_ = c.SetReadDeadline(time.Now().Add(readWait))
	c.SetPongHandler(func(string) error { return c.SetReadDeadline(time.Now().Add(readWait)) })
	go k.pinger()
	return k
}

func (k *Conn) pinger() {
	t := time.NewTicker(pingInterval)
	defer t.Stop()
	for {
		select {
		case <-k.done:
			return
		case <-t.C:
			if k.c.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeWait)) != nil {
				k.Close()
				return
			}
		}
	}
}

// Send envia um JSON.
func (k *Conn) Send(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	_ = k.c.SetWriteDeadline(time.Now().Add(writeWait))
	return k.c.WriteMessage(websocket.TextMessage, raw)
}

// Read lê a próxima mensagem.
func (k *Conn) Read() ([]byte, error) {
	_, raw, err := k.c.ReadMessage()
	if err == nil {
		_ = k.c.SetReadDeadline(time.Now().Add(readWait))
	}
	return raw, err
}

// Close encerra a conexão.
func (k *Conn) Close() {
	k.once.Do(func() {
		close(k.done)
		_ = k.c.Close()
	})
}

type pending struct {
	agentID string
	ch      chan map[string]any
}

// Manager guarda as conexões abertas.
type Manager struct {
	mu       sync.RWMutex
	agents   map[string]*Conn
	realtime map[string]map[string]any
	pending  map[string]pending
	boards   map[*Conn]struct{}
	notify   chan struct{}
}

// NewManager cria o gerenciador.
func NewManager() *Manager {
	m := &Manager{agents: map[string]*Conn{}, realtime: map[string]map[string]any{}, pending: map[string]pending{},
		boards: map[*Conn]struct{}{}, notify: make(chan struct{}, 1)}
	go m.notifier()
	return m
}

// AddAgent registra a conexão do agente. A anterior, se houver, é encerrada.
func (m *Manager) AddAgent(id string, c *websocket.Conn) *Conn {
	k := newConn(c, agentLimit)
	m.mu.Lock()
	old := m.agents[id]
	m.agents[id] = k
	m.mu.Unlock()
	if old != nil {
		old.Close()
	}
	return k
}

// RemoveAgent tira a conexão, se ela ainda for a atual: a queda da antiga não derruba a nova.
func (m *Manager) RemoveAgent(id string, k *Conn) (current bool) {
	m.mu.Lock()
	if m.agents[id] == k {
		current = true
		delete(m.agents, id)
		delete(m.realtime, id)
	}
	m.mu.Unlock()
	k.Close()
	return current
}

// Disconnect encerra a conexão do agente.
func (m *Manager) Disconnect(id string) bool {
	m.mu.RLock()
	k := m.agents[id]
	m.mu.RUnlock()
	return k != nil && m.RemoveAgent(id, k)
}

// Connected informa se o agente está conectado.
func (m *Manager) Connected(id string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.agents[id] != nil
}

// Agents lista os agentes conectados.
func (m *Manager) Agents() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.agents))
	for id := range m.agents {
		out = append(out, id)
	}
	return out
}

// SetRealtime guarda os últimos dados recebidos do agente.
func (m *Manager) SetRealtime(id string, data map[string]any) {
	m.mu.Lock()
	m.realtime[id] = data
	m.mu.Unlock()
}

// Realtime devolve os últimos dados recebidos do agente.
func (m *Manager) Realtime(id string) map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.realtime[id]
}

// Send envia uma mensagem ao agente sem esperar resposta.
func (m *Manager) Send(id string, v any) error {
	m.mu.RLock()
	k := m.agents[id]
	m.mu.RUnlock()
	if k == nil {
		return ErrNotConnected
	}
	return k.Send(v)
}

// Request envia um comando e espera a resposta do agente.
func (m *Manager) Request(ctx context.Context, id string, msg map[string]any, timeout time.Duration) (map[string]any, error) {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	rid := hex.EncodeToString(b)
	msg["request_id"] = rid

	m.mu.Lock()
	k := m.agents[id]
	if k == nil {
		m.mu.Unlock()
		return nil, ErrNotConnected
	}
	ch := make(chan map[string]any, 1)
	m.pending[rid] = pending{id, ch}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.pending, rid)
		m.mu.Unlock()
	}()

	if err := k.Send(msg); err != nil {
		m.RemoveAgent(id, k)
		return nil, fmt.Errorf("envio ao agente: %w", err)
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case res := <-ch:
		return res, nil
	case <-k.done:
		return nil, errors.New("a conexão do agente caiu antes da resposta")
	case <-t.C:
		return nil, errors.New("o agente não respondeu a tempo")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Resolve entrega a resposta de um agente. Um agente não responde pedido feito a outro.
func (m *Manager) Resolve(agentID, requestID string, msg map[string]any) bool {
	m.mu.RLock()
	p, ok := m.pending[requestID]
	m.mu.RUnlock()
	if !ok || p.agentID != agentID {
		return false
	}
	select {
	case p.ch <- msg:
	default:
	}
	return true
}

// AddBoard registra um painel.
func (m *Manager) AddBoard(c *websocket.Conn) *Conn {
	k := newConn(c, browserLimit)
	m.mu.Lock()
	m.boards[k] = struct{}{}
	m.mu.Unlock()
	return k
}

// RemoveBoard tira um painel.
func (m *Manager) RemoveBoard(k *Conn) {
	m.mu.Lock()
	delete(m.boards, k)
	m.mu.Unlock()
	k.Close()
}

// NotifyBoards avisa os painéis que há dados novos. Avisos seguidos são agrupados.
func (m *Manager) NotifyBoards() {
	select {
	case m.notify <- struct{}{}:
	default:
	}
}

func (m *Manager) notifier() {
	for range m.notify {
		m.mu.RLock()
		list := make([]*Conn, 0, len(m.boards))
		for k := range m.boards {
			list = append(list, k)
		}
		m.mu.RUnlock()
		for _, k := range list {
			if k.Send(map[string]any{"type": "update", "timestamp": time.Now().UTC().Format(time.RFC3339)}) != nil {
				m.RemoveBoard(k)
			}
		}
		time.Sleep(2 * time.Second)
	}
}

// CloseAll encerra tudo no desligamento do Server.
func (m *Manager) CloseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range m.agents {
		k.Close()
	}
	for k := range m.boards {
		k.Close()
	}
}
