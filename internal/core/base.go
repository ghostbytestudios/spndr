package core

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	AppName                    = "Spndr"
	ConfigDirName              = ".spndr"
	KeychainService            = "spndr"
	TokenPrefix                = "spndr_"
	RunTokenPrefix             = "spndr_run_"
	DefaultPort                = 8787
	DefaultHost                = "127.0.0.1"
	ReservationTTL             = 15 * time.Minute
	ReservationHeartbeat       = time.Minute
	DefaultOutputTokenEstimate = 1024
	MicrosPerUSD               = 1_000_000
	timeLayout                 = "2006-01-02T15:04:05.000Z"
)

var Version = "2.0.0"

type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func Errorf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func CodeOf(err error) string {
	var coded *Error
	if errors.As(err, &coded) {
		return coded.Code
	}
	return ""
}

func ISO(t time.Time) string { return t.UTC().Format(timeLayout) }

func Home(override string) (string, error) {
	for _, candidate := range []string{override, os.Getenv("SPNDR_HOME")} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return filepath.Abs(trimmed)
		}
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}
	return filepath.Join(user, ConfigDirName), nil
}

func EnsureHome(home string) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	return os.Chmod(home, 0o700)
}

func ConfigFile(home string) string          { return filepath.Join(home, "config.json") }
func DatabaseFile(home string) string        { return filepath.Join(home, "spndr.sqlite") }
func SwitchyardFile(home string) string      { return filepath.Join(home, "switchyard.sqlite") }
func DaemonStateFile(home string) string     { return filepath.Join(home, "daemon.json") }
func DaemonLogFile(home string) string       { return filepath.Join(home, "daemon.log") }
func KeystoreFile(home string) string        { return filepath.Join(home, "keystore.json") }
func PricingOverrideFile(home string) string { return filepath.Join(home, "pricing.json") }

func WritePrivate(file string, data []byte) error {
	if err := EnsureHome(filepath.Dir(file)); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, file)
}

func USDToMicros(usd float64) (int64, error) {
	if math.IsNaN(usd) || math.IsInf(usd, 0) {
		return 0, Errorf("error", "A dollar amount has to be a finite number.")
	}
	return int64(math.Floor(usd*MicrosPerUSD + 0.5)), nil
}

func MicrosToUSD(micros int64) float64 { return float64(micros) / MicrosPerUSD }

func FormatUSD(micros int64) string {
	usd := MicrosToUSD(micros)
	abs := math.Abs(usd)
	switch {
	case abs == 0:
		return "$0.00"
	case abs < 0.01:
		return fmt.Sprintf("$%.6f", usd)
	case abs < 1:
		return fmt.Sprintf("$%.4f", usd)
	}
	return fmt.Sprintf("$%.2f", usd)
}

type CapPeriod string

const (
	Daily   CapPeriod = "daily"
	Monthly CapPeriod = "monthly"
)

func PeriodStart(period CapPeriod, now time.Time) string {
	utc := now.UTC()
	if period == Daily {
		return ISO(time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC))
	}
	return ISO(time.Date(utc.Year(), utc.Month(), 1, 0, 0, 0, 0, time.UTC))
}

func ToCSV(rows [][]string) string {
	var out strings.Builder
	for _, row := range rows {
		for i, cell := range row {
			if i > 0 {
				out.WriteByte(',')
			}
			out.WriteString(csvCell(cell))
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func csvCell(value string) string {
	if value != "" && strings.ContainsRune("=+-@\t\r", rune(value[0])) {
		value = "'" + value
	}
	if strings.ContainsAny(value, "\",\n\r") {
		return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
	}
	return value
}

var secretPattern = regexp.MustCompile(`spndr_[A-Za-z0-9_-]{8,}|sk-ant-[A-Za-z0-9_-]{8,}|sk-or-[A-Za-z0-9_-]{8,}|sk-[A-Za-z0-9_-]{8,}|gsk_[A-Za-z0-9_-]{8,}|xai-[A-Za-z0-9_-]{8,}|AIza[A-Za-z0-9_-]{20,}|whsec_[A-Za-z0-9+/=_-]{8,}|\bsy_[A-Za-z0-9_-]{16,}`)

func Redact(text string) string { return secretPattern.ReplaceAllString(text, "[redacted]") }

type GeneratedToken struct {
	Token string
	Hash  string
	Hint  string
}

func RandomBytes(count int) []byte {
	buf := make([]byte, count)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return buf
}

func RandomString(count int) string {
	return base64.RawURLEncoding.EncodeToString(RandomBytes(count))
}

func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func GenerateToken(prefix string) GeneratedToken {
	token := prefix + RandomString(32)
	return GeneratedToken{Token: token, Hash: HashToken(token), Hint: token[len(token)-4:]}
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func SecretEqual(left, right string) bool {
	a := sha256.Sum256([]byte(left))
	b := sha256.Sum256([]byte(right))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

type CapCheck struct {
	DailyCap     *int64
	MonthlyCap   *int64
	DailySpent   int64
	MonthlySpent int64
	Estimate     int64
}

type CapDecision struct {
	OK       bool
	Period   CapPeriod
	Cap      int64
	Spent    int64
	Estimate int64
}

func DecideCap(in CapCheck) CapDecision {
	if in.DailyCap != nil && in.DailySpent+in.Estimate > *in.DailyCap {
		return CapDecision{Period: Daily, Cap: *in.DailyCap, Spent: in.DailySpent, Estimate: in.Estimate}
	}
	if in.MonthlyCap != nil && in.MonthlySpent+in.Estimate > *in.MonthlyCap {
		return CapDecision{Period: Monthly, Cap: *in.MonthlyCap, Spent: in.MonthlySpent, Estimate: in.Estimate}
	}
	return CapDecision{OK: true, Estimate: in.Estimate}
}
