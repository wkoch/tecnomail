package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/argon2"
	_ "modernc.org/sqlite"

	"tecnomail/internal/triage"
)

const databaseName = "tecnomail.sqlite"

var (
	ErrLocked  = errors.New("cofre bloqueado")
	ErrMissing = errors.New("cofre ainda não configurado")
	ErrLogin   = errors.New("senha incorreta ou cofre indisponível")
)

type Store struct {
	mu   sync.Mutex
	db   *sql.DB
	key  []byte
	lock *os.File
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock, err := lockDirectory(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, databaseName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		lock.Close()
		return nil, err
	}
	file.Close()
	store, err := open(path)
	if err != nil {
		lock.Close()
		return nil, err
	}
	store.lock = lock
	return store, nil
}

func Demo(state triage.State) (*Store, error) {
	store, err := open(":memory:")
	if err != nil {
		return nil, err
	}
	store.key = randBytes(32)
	if err := store.initialize(randBytes(16), state); err != nil {
		store.Close()
		return nil, err
	}
	return store, nil
}

func open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS vault (
		id INTEGER PRIMARY KEY CHECK(id=1),
		salt BLOB NOT NULL,
		payload BLOB NOT NULL
	)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.key)
	err := s.db.Close()
	if s.lock != nil {
		return errors.Join(err, s.lock.Close())
	}
	return err
}

func Reset(dir string) error {
	lock, err := lockDirectory(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	for _, suffix := range []string{"-wal", "-shm", "-journal", ""} {
		if err := os.Remove(filepath.Join(dir, databaseName+suffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *Store) Initialized() (bool, error) {
	var marker int
	err := s.db.QueryRow("SELECT 1 FROM vault WHERE id=1").Scan(&marker)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) Setup(password string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(password) < 12 || len(password) > 128 {
		return errors.New("use uma senha de 12 a 128 bytes")
	}
	if initialized, err := s.Initialized(); initialized || err != nil {
		return errors.New("não foi possível iniciar o cofre")
	}
	salt := randBytes(16)
	s.key = derive(password, salt)
	if err := s.initialize(salt, triage.NewState()); err != nil {
		clear(s.key)
		s.key = nil
		return err
	}
	return nil
}

func (s *Store) Unlock(password string) error {
	if len(password) < 12 || len(password) > 128 {
		return ErrLogin
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var salt, payload []byte
	if err := s.db.QueryRow("SELECT salt, payload FROM vault WHERE id=1").Scan(&salt, &payload); err != nil {
		return ErrLogin
	}
	if len(salt) != 16 {
		return ErrLogin
	}
	key := derive(password, salt)
	plaintext, err := decrypt(key, payload)
	if err != nil {
		clear(key)
		return ErrLogin
	}
	clear(plaintext)
	clear(s.key)
	s.key = key
	return nil
}

func (s *Store) Snapshot() (triage.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read()
}

// Update serializes a read-modify-write and persists it in a single SQLite
// statement. Neither the callback nor SQLite receives the encryption key.
func (s *Store) Update(apply func(*triage.State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.read()
	if err != nil {
		return err
	}
	if err := apply(&state); err != nil {
		return err
	}
	payload, err := encode(s.key, state)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("UPDATE vault SET payload=? WHERE id=1", payload)
	return err
}

func (s *Store) initialize(salt []byte, state triage.State) error {
	payload, err := encode(s.key, state)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("INSERT INTO vault VALUES(1,?,?)", salt, payload)
	return err
}

func (s *Store) read() (triage.State, error) {
	if len(s.key) == 0 {
		return triage.State{}, ErrLocked
	}
	var payload []byte
	err := s.db.QueryRow("SELECT payload FROM vault WHERE id=1").Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return triage.State{}, ErrMissing
	}
	if err != nil {
		return triage.State{}, err
	}
	data, err := decrypt(s.key, payload)
	if err != nil {
		return triage.State{}, err
	}
	defer clear(data)
	state := triage.NewState()
	err = json.Unmarshal(data, &state)
	state.Migrate()
	return state, err
}

func derive(password string, salt []byte) []byte {
	input := []byte(password)
	defer clear(input)
	return argon2.IDKey(input, salt, 3, 64*1024, 2, 32)
}

const aad = "tecnomail:vault:v3"
const priorAAD = "tecnomail:vault:v2"
const legacyAAD = "tecnomail:vault:v1"

func encode(key []byte, state triage.State) ([]byte, error) {
	data, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	defer clear(data)
	aead := encryption(key)
	nonce := randBytes(aead.NonceSize())
	return aead.Seal(nonce, nonce, data, []byte(aad)), nil
}

func decrypt(key, payload []byte) ([]byte, error) {
	aead := encryption(key)
	size := aead.NonceSize()
	if len(payload) < size {
		return nil, ErrLogin
	}
	for _, version := range []string{aad, priorAAD, legacyAAD} {
		data, err := aead.Open(nil, payload[:size], payload[size:], []byte(version))
		if err == nil {
			return data, nil
		}
	}
	return nil, ErrLogin
}

func encryption(key []byte) cipher.AEAD {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(fmt.Sprintf("invalid vault key: %v", err))
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(fmt.Sprintf("invalid vault cipher: %v", err))
	}
	return aead
}

func randBytes(size int) []byte {
	data := make([]byte, size)
	rand.Read(data)
	return data
}

func lockDirectory(dir string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(dir, "tecnomail.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := tryLock(file); err != nil {
		file.Close()
		return nil, errors.New("cofre em uso ou diretório sem suporte a bloqueio")
	}
	return file, nil
}
