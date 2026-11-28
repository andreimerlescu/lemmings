package plan

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// EvalContext carries per-lemming execution context for template rendering,
// built-in generators, feeder lookups, and conditional expression evaluation.
//
// Concurrency policy (R1, C2): EvalContext is owned by a single lemming
// goroutine for the duration of a step evaluation. RNG (*math/rand.Rand) is
// NOT safe for concurrent use across goroutines; each lemming supplies its own
// *rand.Rand. Feeds maps feeder name -> current row copy.
type EvalContext struct {
	LemmingNumber int64
	LemmingID     string
	StepNumber    int
	IterNumber    int
	RNG           *rand.Rand
	Now           func() time.Time
	Feeds         map[string]map[string]string
}

type generatorFunc func(args []string, ctx *EvalContext) (string, error)

const (
	ulidAlphabet   = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	nanoidAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ_abcdefghijklmnopqrstuvwxyz-"

	maxSeqCounterKeys    = 4096
	maxGeneratorDuration = 100 * 365 * 24 * time.Hour
)

type boundedCounterMap struct {
	mu       sync.Mutex
	counters map[string]*atomic.Int64 // guarded by mu
	order    []string                 // guarded by mu; FIFO eviction bound (R3)
	capacity int
}

func newBoundedCounterMap(capacity int) *boundedCounterMap {
	return &boundedCounterMap{
		counters: make(map[string]*atomic.Int64),
		capacity: capacity,
	}
}

func (m *boundedCounterMap) next(key string) int64 {
	m.mu.Lock()
	c, ok := m.counters[key]
	if !ok {
		if len(m.counters) >= m.capacity && len(m.order) > 0 {
			evict := m.order[0]
			m.order = m.order[1:]
			delete(m.counters, evict)
		}
		c = new(atomic.Int64)
		m.counters[key] = c
		m.order = append(m.order, key)
	}
	m.mu.Unlock()
	return c.Add(1)
}

var (
	globalSeqCounters      = newBoundedCounterMap(maxSeqCounterKeys)
	globalRangeSeqCounters = newBoundedCounterMap(maxSeqCounterKeys)
)

// generatorRegistry is immutable after package initialization (R1).
var generatorRegistry = map[string]generatorFunc{
	// Identity & Counters (10)
	"uuid":        genUUID,
	"ulid":        genULID,
	"nanoid":      genNanoID,
	"hex":         genHex,
	"base64":      genBase64,
	"seq":         genSeq,
	"lemming_num": genLemmingNum,
	"lemming_id":  genLemmingID,
	"step_num":    genStepNum,
	"iter_num":    genIterNum,

	// Numbers & Selection (6)
	"rand_int":   genRandInt,
	"rand_float": genRandFloat,
	"rand_bool":  genRandBool,
	"pick":       genPick,
	"weighted":   genWeighted,
	"range_seq":  genRangeSeq,

	// Timestamps (6)
	"now_unix":       genNowUnix,
	"now_ms":         genNowMS,
	"now_rfc3339":    genNowRFC3339,
	"now_iso_date":   genNowISODate,
	"past_rfc3339":   genPastRFC3339,
	"future_rfc3339": genFutureRFC3339,

	// Entities (14)
	"email":      genEmail,
	"username":   genUsername,
	"first_name": genFirstName,
	"last_name":  genLastName,
	"full_name":  genFullName,
	"company":    genCompany,
	"slug":       genSlug,
	"word":       genWord,
	"sentence":   genSentence,
	"ipv4":       genIPv4,
	"ipv6":       genIPv6,
	"user_agent": genUserAgent,
	"country":    genCountry,
	"city":       genCity,

	// Commerce & Transforms (10)
	"locale":      genLocale,
	"currency":    genCurrency,
	"price":       genPrice,
	"phone":       genPhone,
	"semver":      genSemver,
	"sha256":      genSHA256,
	"url_encode":  genURLEncode,
	"json_escape": genJSONEscape,
	"lower":       genLower,
	"upper":       genUpper,
}

var sortedGeneratorNames = func() []string {
	names := make([]string, 0, len(generatorRegistry))
	for k := range generatorRegistry {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}()

// ListGenerators returns a freshly allocated sorted slice of all registered
// built-in generator names.
func ListGenerators() []string {
	return slices.Clone(sortedGeneratorNames)
}

func isRegisteredGenerator(name string) bool {
	_, ok := generatorRegistry[name]
	return ok
}

// EvalGenerator invokes the named built-in generator with args and ctx.
// Unknown generator names and invalid arguments fail closed with clear,
// secret-free errors (S5, S7).
func EvalGenerator(name string, args []string, ctx *EvalContext) (string, error) {
	fn, ok := generatorRegistry[name]
	if !ok {
		return "", fmt.Errorf("unknown generator %q", name)
	}
	return fn(args, ctx)
}

// --- Deterministic RNG & clock helpers ---

func evalNow(ctx *EvalContext) time.Time {
	if ctx != nil && ctx.Now != nil {
		return ctx.Now().UTC()
	}
	return time.Now().UTC()
}

func rngUint64(ctx *EvalContext) uint64 {
	if ctx != nil && ctx.RNG != nil {
		return ctx.RNG.Uint64()
	}
	return rand.Uint64()
}

func rngIntn(ctx *EvalContext, n int) int {
	if n <= 1 {
		return 0
	}
	if ctx != nil && ctx.RNG != nil {
		return ctx.RNG.Intn(n)
	}
	return rand.Intn(n)
}

func rngInt63n(ctx *EvalContext, n int64) int64 {
	if n <= 1 {
		return 0
	}
	if ctx != nil && ctx.RNG != nil {
		return ctx.RNG.Int63n(n)
	}
	return rand.Int63n(n)
}

func rngFloat64(ctx *EvalContext) float64 {
	if ctx != nil && ctx.RNG != nil {
		return ctx.RNG.Float64()
	}
	return rand.Float64()
}

// rngUint64N returns a uniform random uint64 in [0, n) using unbiased rejection
// sampling so large int64 spans avoid modulo bias and overflow.
func rngUint64N(ctx *EvalContext, n uint64) uint64 {
	if n <= 1 {
		return 0
	}
	if n&(n-1) == 0 {
		return rngUint64(ctx) & (n - 1)
	}
	maxValid := math.MaxUint64 - (math.MaxUint64 % n)
	for {
		v := rngUint64(ctx)
		if v < maxValid {
			return v % n
		}
	}
}

func fillRandomBytes(ctx *EvalContext, dst []byte) {
	for i := 0; i < len(dst); {
		v := rngUint64(ctx)
		for shift := 0; shift < 8 && i < len(dst); shift++ {
			dst[i] = byte(v >> (shift * 8))
			i++
		}
	}
}

func pickFrom(ctx *EvalContext, list []string) string {
	return list[rngIntn(ctx, len(list))]
}

func requireNoArgs(name string, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("generator %q takes no arguments (got %d)", name, len(args))
	}
	return nil
}

func parseOptionalIntArg(name string, args []string, def, minVal, maxVal int) (int, error) {
	if len(args) == 0 {
		return def, nil
	}
	if len(args) > 1 {
		return 0, fmt.Errorf("generator %q accepts at most 1 argument (got %d)", name, len(args))
	}
	n, err := strconv.Atoi(strings.TrimSpace(args[0]))
	if err != nil {
		return 0, fmt.Errorf("generator %q: invalid integer argument", name)
	}
	if n < minVal || n > maxVal {
		return 0, fmt.Errorf("generator %q: argument %d out of range [%d, %d]", name, n, minVal, maxVal)
	}
	return n, nil
}

func parseGeneratorDuration(name, raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("generator %q: duration must not be empty", name)
	}
	var d time.Duration
	if strings.HasSuffix(s, "d") && len(s) > 1 {
		daysStr := s[:len(s)-1]
		days, err := strconv.ParseInt(daysStr, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("generator %q: invalid duration", name)
		}
		if days < 0 || days > int64(maxGeneratorDuration/(24*time.Hour)) {
			return 0, fmt.Errorf("generator %q: duration out of range", name)
		}
		d = time.Duration(days) * 24 * time.Hour
	} else {
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("generator %q: invalid duration", name)
		}
		d = parsed
	}
	if d < 0 || d > maxGeneratorDuration {
		return 0, fmt.Errorf("generator %q: duration out of range [0, %s]", name, maxGeneratorDuration)
	}
	return d, nil
}

// --- Identity & Counters (10) ---

func genUUID(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("uuid", args); err != nil {
		return "", err
	}
	var b [16]byte
	fillRandomBytes(ctx, b[:])
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func genULID(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("ulid", args); err != nil {
		return "", err
	}
	ms := evalNow(ctx).UnixMilli()
	if ms < 0 {
		ms = 0
	}
	ts := uint64(ms) & ((1 << 48) - 1)

	var rnd [10]byte
	fillRandomBytes(ctx, rnd[:])

	var out [26]byte
	// 48-bit timestamp -> 10 Crockford Base32 chars (50 bits, top 2 bits zero)
	out[0] = ulidAlphabet[(ts>>45)&0x1f]
	out[1] = ulidAlphabet[(ts>>40)&0x1f]
	out[2] = ulidAlphabet[(ts>>35)&0x1f]
	out[3] = ulidAlphabet[(ts>>30)&0x1f]
	out[4] = ulidAlphabet[(ts>>25)&0x1f]
	out[5] = ulidAlphabet[(ts>>20)&0x1f]
	out[6] = ulidAlphabet[(ts>>15)&0x1f]
	out[7] = ulidAlphabet[(ts>>10)&0x1f]
	out[8] = ulidAlphabet[(ts>>5)&0x1f]
	out[9] = ulidAlphabet[ts&0x1f]

	// First 40 random bits (rnd[0..4]) -> 8 Crockford Base32 chars
	r1 := uint64(rnd[0])<<32 | uint64(rnd[1])<<24 | uint64(rnd[2])<<16 | uint64(rnd[3])<<8 | uint64(rnd[4])
	out[10] = ulidAlphabet[(r1>>35)&0x1f]
	out[11] = ulidAlphabet[(r1>>30)&0x1f]
	out[12] = ulidAlphabet[(r1>>25)&0x1f]
	out[13] = ulidAlphabet[(r1>>20)&0x1f]
	out[14] = ulidAlphabet[(r1>>15)&0x1f]
	out[15] = ulidAlphabet[(r1>>10)&0x1f]
	out[16] = ulidAlphabet[(r1>>5)&0x1f]
	out[17] = ulidAlphabet[r1&0x1f]

	// Second 40 random bits (rnd[5..9]) -> 8 Crockford Base32 chars
	r2 := uint64(rnd[5])<<32 | uint64(rnd[6])<<24 | uint64(rnd[7])<<16 | uint64(rnd[8])<<8 | uint64(rnd[9])
	out[18] = ulidAlphabet[(r2>>35)&0x1f]
	out[19] = ulidAlphabet[(r2>>30)&0x1f]
	out[20] = ulidAlphabet[(r2>>25)&0x1f]
	out[21] = ulidAlphabet[(r2>>20)&0x1f]
	out[22] = ulidAlphabet[(r2>>15)&0x1f]
	out[23] = ulidAlphabet[(r2>>10)&0x1f]
	out[24] = ulidAlphabet[(r2>>5)&0x1f]
	out[25] = ulidAlphabet[r2&0x1f]

	return string(out[:]), nil
}

func genNanoID(args []string, ctx *EvalContext) (string, error) {
	length, err := parseOptionalIntArg("nanoid", args, 21, 1, 128)
	if err != nil {
		return "", err
	}
	raw := make([]byte, length)
	fillRandomBytes(ctx, raw)
	out := make([]byte, length)
	for i, b := range raw {
		out[i] = nanoidAlphabet[b&63]
	}
	return string(out), nil
}

func genHex(args []string, ctx *EvalContext) (string, error) {
	nBytes, err := parseOptionalIntArg("hex", args, 16, 1, 256)
	if err != nil {
		return "", err
	}
	raw := make([]byte, nBytes)
	fillRandomBytes(ctx, raw)
	return hex.EncodeToString(raw), nil
}

func genBase64(args []string, ctx *EvalContext) (string, error) {
	nBytes, err := parseOptionalIntArg("base64", args, 16, 1, 256)
	if err != nil {
		return "", err
	}
	raw := make([]byte, nBytes)
	fillRandomBytes(ctx, raw)
	return base64.StdEncoding.EncodeToString(raw), nil
}

func genSeq(args []string, _ *EvalContext) (string, error) {
	if len(args) > 1 {
		return "", fmt.Errorf("generator \"seq\" accepts at most 1 argument (got %d)", len(args))
	}
	key := "default"
	if len(args) == 1 {
		k := strings.TrimSpace(args[0])
		if k == "" || hasControlChars(k) {
			return "", errors.New("generator \"seq\": invalid sequence key")
		}
		key = k
	}
	return strconv.FormatInt(globalSeqCounters.next(key), 10), nil
}

func genLemmingNum(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("lemming_num", args); err != nil {
		return "", err
	}
	if ctx == nil {
		return "0", nil
	}
	return strconv.FormatInt(ctx.LemmingNumber, 10), nil
}

func genLemmingID(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("lemming_id", args); err != nil {
		return "", err
	}
	if ctx == nil {
		return "", nil
	}
	return ctx.LemmingID, nil
}

func genStepNum(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("step_num", args); err != nil {
		return "", err
	}
	if ctx == nil {
		return "0", nil
	}
	return strconv.Itoa(ctx.StepNumber), nil
}

func genIterNum(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("iter_num", args); err != nil {
		return "", err
	}
	if ctx == nil {
		return "0", nil
	}
	return strconv.Itoa(ctx.IterNumber), nil
}

// --- Numbers & Selection (6) ---

func genRandInt(args []string, ctx *EvalContext) (string, error) {
	if len(args) != 2 {
		return "", fmt.Errorf("generator \"rand_int\" requires 2 arguments (min max), got %d", len(args))
	}
	minVal, err := strconv.ParseInt(strings.TrimSpace(args[0]), 10, 64)
	if err != nil {
		return "", errors.New("generator \"rand_int\": invalid min integer")
	}
	maxVal, err := strconv.ParseInt(strings.TrimSpace(args[1]), 10, 64)
	if err != nil {
		return "", errors.New("generator \"rand_int\": invalid max integer")
	}
	if minVal > maxVal {
		return "", fmt.Errorf("generator \"rand_int\": min %d > max %d", minVal, maxVal)
	}
	span := uint64(maxVal) - uint64(minVal)
	if span == 0 {
		return strconv.FormatInt(minVal, 10), nil
	}
	if span == math.MaxUint64 {
		return strconv.FormatInt(int64(rngUint64(ctx)), 10), nil
	}
	off := rngUint64N(ctx, span+1)
	return strconv.FormatInt(int64(uint64(minVal)+off), 10), nil
}

func genRandFloat(args []string, ctx *EvalContext) (string, error) {
	if len(args) < 2 || len(args) > 3 {
		return "", fmt.Errorf("generator \"rand_float\" requires 2 or 3 arguments (min max [prec]), got %d", len(args))
	}
	minVal, err := strconv.ParseFloat(strings.TrimSpace(args[0]), 64)
	if err != nil || math.IsNaN(minVal) || math.IsInf(minVal, 0) {
		return "", errors.New("generator \"rand_float\": invalid min float")
	}
	maxVal, err := strconv.ParseFloat(strings.TrimSpace(args[1]), 64)
	if err != nil || math.IsNaN(maxVal) || math.IsInf(maxVal, 0) {
		return "", errors.New("generator \"rand_float\": invalid max float")
	}
	if minVal > maxVal {
		return "", errors.New("generator \"rand_float\": min must be <= max")
	}
	diff := maxVal - minVal
	if math.IsInf(diff, 0) || math.IsNaN(diff) {
		return "", errors.New("generator \"rand_float\": range overflows float64")
	}
	prec := 2
	if len(args) == 3 {
		p, err := strconv.Atoi(strings.TrimSpace(args[2]))
		if err != nil || p < 0 || p > 10 {
			return "", errors.New("generator \"rand_float\": precision must be an integer in [0, 10]")
		}
		prec = p
	}
	v := minVal + rngFloat64(ctx)*diff
	return strconv.FormatFloat(v, 'f', prec, 64), nil
}

func genRandBool(args []string, ctx *EvalContext) (string, error) {
	if len(args) > 1 {
		return "", fmt.Errorf("generator \"rand_bool\" accepts at most 1 argument ([prob]), got %d", len(args))
	}
	prob := 0.5
	if len(args) == 1 {
		p, err := strconv.ParseFloat(strings.TrimSpace(args[0]), 64)
		if err != nil || math.IsNaN(p) || math.IsInf(p, 0) || p < 0 || p > 1 {
			return "", errors.New("generator \"rand_bool\": probability must be a finite number in [0, 1]")
		}
		prob = p
	}
	if prob == 0 {
		return "false", nil
	}
	if prob == 1 {
		return "true", nil
	}
	if rngFloat64(ctx) < prob {
		return "true", nil
	}
	return "false", nil
}

func genPick(args []string, ctx *EvalContext) (string, error) {
	if len(args) == 0 {
		return "", errors.New("generator \"pick\" requires at least 1 option")
	}
	var choices []string
	if len(args) == 1 && strings.Contains(args[0], ",") {
		for _, part := range strings.Split(args[0], ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				choices = append(choices, trimmed)
			}
		}
	} else {
		choices = args
	}
	if len(choices) == 0 {
		return "", errors.New("generator \"pick\" requires at least 1 non-empty option")
	}
	return pickFrom(ctx, choices), nil
}

func genWeighted(args []string, ctx *EvalContext) (string, error) {
	if len(args) == 0 {
		return "", errors.New("generator \"weighted\" requires at least 1 weighted entry (value:weight)")
	}
	var rawEntries []string
	if len(args) == 1 {
		rawEntries = strings.Split(args[0], ",")
	} else {
		for _, a := range args {
			rawEntries = append(rawEntries, strings.Split(a, ",")...)
		}
	}
	type weightedItem struct {
		val    string
		weight float64
	}
	items := make([]weightedItem, 0, len(rawEntries))
	var total float64
	for _, entry := range rawEntries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		colon := strings.LastIndexByte(entry, ':')
		if colon <= 0 || colon == len(entry)-1 {
			return "", errors.New("generator \"weighted\": entries must have value:weight format")
		}
		val := strings.TrimSpace(entry[:colon])
		w, err := strconv.ParseFloat(strings.TrimSpace(entry[colon+1:]), 64)
		if err != nil || math.IsNaN(w) || math.IsInf(w, 0) || w <= 0 {
			return "", errors.New("generator \"weighted\": weights must be positive finite numbers")
		}
		if math.IsInf(total+w, 0) {
			return "", errors.New("generator \"weighted\": total weight overflows float64")
		}
		total += w
		items = append(items, weightedItem{val: val, weight: w})
	}
	if len(items) == 0 {
		return "", errors.New("generator \"weighted\" requires at least 1 valid entry")
	}
	target := rngFloat64(ctx) * total
	var acc float64
	for _, it := range items {
		acc += it.weight
		if target < acc {
			return it.val, nil
		}
	}
	return items[len(items)-1].val, nil
}

func genRangeSeq(args []string, _ *EvalContext) (string, error) {
	if len(args) != 2 {
		return "", fmt.Errorf("generator \"range_seq\" requires 2 arguments (min max), got %d", len(args))
	}
	minVal, err := strconv.ParseInt(strings.TrimSpace(args[0]), 10, 64)
	if err != nil {
		return "", errors.New("generator \"range_seq\": invalid min integer")
	}
	maxVal, err := strconv.ParseInt(strings.TrimSpace(args[1]), 10, 64)
	if err != nil {
		return "", errors.New("generator \"range_seq\": invalid max integer")
	}
	if minVal > maxVal {
		return "", fmt.Errorf("generator \"range_seq\": min %d > max %d", minVal, maxVal)
	}
	key := fmt.Sprintf("%d:%d", minVal, maxVal)
	idx := uint64(globalRangeSeqCounters.next(key) - 1)
	span := uint64(maxVal) - uint64(minVal)
	if span == 0 {
		return strconv.FormatInt(minVal, 10), nil
	}
	if span == math.MaxUint64 {
		return strconv.FormatInt(int64(uint64(minVal)+idx), 10), nil
	}
	off := idx % (span + 1)
	return strconv.FormatInt(int64(uint64(minVal)+off), 10), nil
}

// --- Timestamps (6) ---

func genNowUnix(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("now_unix", args); err != nil {
		return "", err
	}
	return strconv.FormatInt(evalNow(ctx).Unix(), 10), nil
}

func genNowMS(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("now_ms", args); err != nil {
		return "", err
	}
	return strconv.FormatInt(evalNow(ctx).UnixMilli(), 10), nil
}

func genNowRFC3339(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("now_rfc3339", args); err != nil {
		return "", err
	}
	return evalNow(ctx).Format(time.RFC3339), nil
}

func genNowISODate(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("now_iso_date", args); err != nil {
		return "", err
	}
	return evalNow(ctx).Format("2006-01-02"), nil
}

func genPastRFC3339(args []string, ctx *EvalContext) (string, error) {
	return genOffsetRFC3339("past_rfc3339", args, ctx, -1)
}

func genFutureRFC3339(args []string, ctx *EvalContext) (string, error) {
	return genOffsetRFC3339("future_rfc3339", args, ctx, 1)
}

func genOffsetRFC3339(name string, args []string, ctx *EvalContext, sign int64) (string, error) {
	if len(args) > 1 {
		return "", fmt.Errorf("generator %q accepts at most 1 argument ([max_dur]), got %d", name, len(args))
	}
	maxDur := 24 * time.Hour
	if len(args) == 1 {
		d, err := parseGeneratorDuration(name, args[0])
		if err != nil {
			return "", err
		}
		maxDur = d
	}
	var offset time.Duration
	if maxDur > 0 {
		offset = time.Duration(rngInt63n(ctx, int64(maxDur)+1))
	}
	return evalNow(ctx).Add(time.Duration(sign) * offset).Format(time.RFC3339), nil
}

// --- Entities (14) ---

var (
	firstNames = []string{
		"Ada", "Alan", "Alice", "Amara", "Arthur", "Beatrice", "Caleb", "Clara",
		"Dante", "Diana", "Elena", "Elias", "Freya", "Gideon", "Grace", "Hannah",
		"Hugo", "Iris", "Jasper", "Juno", "Kai", "Klara", "Leo", "Linus",
		"Maya", "Milo", "Nadia", "Nolan", "Olive", "Oscar", "Priya", "Quinn",
		"Rowan", "Soren", "Tessa", "Theo", "Uma", "Victor", "Wren", "Zara",
	}
	lastNames = []string{
		"Abbot", "Adler", "Alvarez", "Bauer", "Bennett", "Brooks", "Caldwell", "Chandra",
		"Chen", "Coleman", "Dalton", "Dawson", "Ellis", "Fischer", "Foster", "Garcia",
		"Grant", "Hayes", "Hoffman", "Ito", "Jensen", "Keller", "Kim", "Larsen",
		"Mercer", "Morales", "Nakamura", "Novak", "Okafor", "Patel", "Quinn", "Reed",
		"Richter", "Santos", "Silva", "Sutton", "Takahashi", "Vance", "Walsh", "Zimmer",
	}
	companyPrefixes = []string{
		"Apex", "Arcadia", "Cobalt", "Helios", "Hyperion", "Kestrel", "Lumen", "Meridian",
		"Nebula", "Nimbus", "Nordic", "Nova", "Obsidian", "Orion", "Pulse", "Quantum",
		"Solstice", "Stratos", "Vector", "Vertex",
	}
	companySuffixes = []string{
		"Analytics", "Cloud", "Compute", "Data", "Dynamics", "Labs", "Logic", "Networks",
		"Robotics", "Security", "Software", "Systems", "Technologies", "Ventures", "Works",
	}
	userAdjectives = []string{
		"amber", "brisk", "calm", "cobalt", "crisp", "cyber", "eager", "fast",
		"gold", "keen", "lunar", "neon", "nimble", "polar", "quiet", "rapid",
		"silver", "solar", "swift", "vivid",
	}
	vocabWords = []string{
		"alpha", "anchor", "archive", "aurora", "beacon", "binary", "bridge", "buffer",
		"cache", "canopy", "cipher", "circuit", "client", "cloud", "cluster", "comet",
		"compass", "conduit", "console", "core", "crystal", "cursor", "delta", "echo",
		"engine", "epoch", "fabric", "fiber", "filter", "forge", "frame", "gateway",
		"glacier", "graph", "harbor", "horizon", "index", "kernel", "lantern", "lattice",
		"ledger", "matrix", "meadow", "mesh", "metric", "module", "nexus", "orbit",
		"packet", "parser", "photon", "pipeline", "planet", "portal", "prism", "pulse",
		"quartz", "queue", "radar", "relay", "router", "schema", "signal", "socket",
	}
	syntheticUserAgents = []string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_6_1) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.6 Safari/605.1.15",
		"Mozilla/5.0 (X11; Linux x86_64; rv:130.0) Gecko/20100101 Firefox/130.0",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36 Edg/128.0.0.0",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_6_1) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.6 Mobile/15E148 Safari/604.1",
		"Mozilla/5.0 (Linux; Android 14; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Mobile Safari/537.36",
	}
	countryCodes = []string{
		"AU", "BR", "CA", "CH", "DE", "DK", "ES", "FI", "FR", "GB",
		"IE", "IT", "JP", "KR", "NL", "NO", "NZ", "SE", "SG", "US",
	}
	cityNames = []string{
		"Amsterdam", "Austin", "Berlin", "Boston", "Chicago", "Copenhagen", "Denver", "Dublin",
		"Edinburgh", "Helsinki", "Lisbon", "London", "Madrid", "Melbourne", "Montreal", "Munich",
		"Oslo", "Ottawa", "Paris", "Portland", "Seattle", "Seoul", "Singapore", "Stockholm",
		"Sydney", "Tokyo", "Toronto", "Vancouver", "Vienna", "Zurich",
	}
	localeCodes = []string{
		"en-US", "en-GB", "en-CA", "en-AU", "de-DE", "fr-FR", "es-ES",
		"it-IT", "nl-NL", "sv-SE", "ja-JP", "ko-KR", "pt-BR", "zh-CN",
	}
	currencyCodes = []string{
		"USD", "EUR", "GBP", "CAD", "AUD", "CHF", "JPY", "KRW", "SEK", "NOK", "SGD", "BRL", "NZD",
	}
	rfc5737Prefixes = []string{"192.0.2", "198.51.100", "203.0.113"}
)

func genEmail(args []string, ctx *EvalContext) (string, error) {
	if len(args) > 1 {
		return "", fmt.Errorf("generator \"email\" accepts at most 1 argument ([domain]), got %d", len(args))
	}
	domain := "example.test"
	if len(args) == 1 {
		d := strings.TrimSpace(args[0])
		if d == "" || hasControlChars(d) || strings.ContainsAny(d, " \t@/") {
			return "", errors.New("generator \"email\": invalid domain")
		}
		domain = strings.ToLower(d)
	}
	first := strings.ToLower(pickFrom(ctx, firstNames))
	last := strings.ToLower(pickFrom(ctx, lastNames))
	num := rngIntn(ctx, 10000)
	return fmt.Sprintf("%s.%s.%04d@%s", first, last, num, domain), nil
}

func genUsername(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("username", args); err != nil {
		return "", err
	}
	adj := pickFrom(ctx, userAdjectives)
	noun := pickFrom(ctx, vocabWords)
	num := rngIntn(ctx, 10000)
	return fmt.Sprintf("%s_%s_%04d", adj, noun, num), nil
}

func genFirstName(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("first_name", args); err != nil {
		return "", err
	}
	return pickFrom(ctx, firstNames), nil
}

func genLastName(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("last_name", args); err != nil {
		return "", err
	}
	return pickFrom(ctx, lastNames), nil
}

func genFullName(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("full_name", args); err != nil {
		return "", err
	}
	return pickFrom(ctx, firstNames) + " " + pickFrom(ctx, lastNames), nil
}

func genCompany(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("company", args); err != nil {
		return "", err
	}
	return pickFrom(ctx, companyPrefixes) + " " + pickFrom(ctx, companySuffixes), nil
}

func genSlug(args []string, ctx *EvalContext) (string, error) {
	count, err := parseOptionalIntArg("slug", args, 3, 1, 20)
	if err != nil {
		return "", err
	}
	parts := make([]string, count)
	for i := range count {
		parts[i] = pickFrom(ctx, vocabWords)
	}
	return strings.Join(parts, "-"), nil
}

func genWord(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("word", args); err != nil {
		return "", err
	}
	return pickFrom(ctx, vocabWords), nil
}

func genSentence(args []string, ctx *EvalContext) (string, error) {
	count, err := parseOptionalIntArg("sentence", args, 8, 1, 100)
	if err != nil {
		return "", err
	}
	parts := make([]string, count)
	for i := range count {
		w := pickFrom(ctx, vocabWords)
		if i == 0 && len(w) > 0 {
			w = strings.ToUpper(w[:1]) + w[1:]
		}
		parts[i] = w
	}
	return strings.Join(parts, " ") + ".", nil
}

func genIPv4(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("ipv4", args); err != nil {
		return "", err
	}
	prefix := pickFrom(ctx, rfc5737Prefixes)
	host := 1 + rngIntn(ctx, 254)
	return fmt.Sprintf("%s.%d", prefix, host), nil
}

func genIPv6(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("ipv6", args); err != nil {
		return "", err
	}
	var raw [16]byte
	// RFC 3849 documentation prefix 2001:db8::/32
	raw[0] = 0x20
	raw[1] = 0x01
	raw[2] = 0x0d
	raw[3] = 0xb8
	fillRandomBytes(ctx, raw[4:])
	return netip.AddrFrom16(raw).String(), nil
}

func genUserAgent(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("user_agent", args); err != nil {
		return "", err
	}
	return pickFrom(ctx, syntheticUserAgents), nil
}

func genCountry(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("country", args); err != nil {
		return "", err
	}
	return pickFrom(ctx, countryCodes), nil
}

func genCity(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("city", args); err != nil {
		return "", err
	}
	return pickFrom(ctx, cityNames), nil
}

// --- Commerce & Transforms (10) ---

func genLocale(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("locale", args); err != nil {
		return "", err
	}
	return pickFrom(ctx, localeCodes), nil
}

func genCurrency(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("currency", args); err != nil {
		return "", err
	}
	return pickFrom(ctx, currencyCodes), nil
}

func genPrice(args []string, ctx *EvalContext) (string, error) {
	minVal, maxVal := 1.00, 999.99
	switch len(args) {
	case 0:
	case 2:
		var err error
		minVal, err = strconv.ParseFloat(strings.TrimSpace(args[0]), 64)
		if err != nil || math.IsNaN(minVal) || math.IsInf(minVal, 0) || minVal < 0 {
			return "", errors.New("generator \"price\": invalid min price")
		}
		maxVal, err = strconv.ParseFloat(strings.TrimSpace(args[1]), 64)
		if err != nil || math.IsNaN(maxVal) || math.IsInf(maxVal, 0) || maxVal < minVal {
			return "", errors.New("generator \"price\": invalid max price")
		}
		if math.IsInf(maxVal-minVal, 0) {
			return "", errors.New("generator \"price\": range overflows float64")
		}
	default:
		return "", fmt.Errorf("generator \"price\" takes 0 or 2 arguments ([min max]), got %d", len(args))
	}
	v := minVal + rngFloat64(ctx)*(maxVal-minVal)
	return strconv.FormatFloat(v, 'f', 2, 64), nil
}

func genPhone(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("phone", args); err != nil {
		return "", err
	}
	// Fictional NANP +1-555-01XX-XXXX range (never dials a real subscriber).
	return fmt.Sprintf("+1-555-01%02d-%04d", rngIntn(ctx, 100), rngIntn(ctx, 10000)), nil
}

func genSemver(args []string, ctx *EvalContext) (string, error) {
	if err := requireNoArgs("semver", args); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%d.%d", rngIntn(ctx, 10), rngIntn(ctx, 20), rngIntn(ctx, 100)), nil
}

func requireTransformInput(name string, args []string) (string, error) {
	if len(args) == 0 {
		return "", fmt.Errorf("generator %q requires an input argument", name)
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return strings.Join(args, " "), nil
}

func genSHA256(args []string, _ *EvalContext) (string, error) {
	in, err := requireTransformInput("sha256", args)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(in))
	return hex.EncodeToString(sum[:]), nil
}

func genURLEncode(args []string, _ *EvalContext) (string, error) {
	in, err := requireTransformInput("url_encode", args)
	if err != nil {
		return "", err
	}
	return url.QueryEscape(in), nil
}

func genJSONEscape(args []string, _ *EvalContext) (string, error) {
	in, err := requireTransformInput("json_escape", args)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(in); err != nil {
		return "", errors.New("generator \"json_escape\": encode failed")
	}
	encoded := strings.TrimSuffix(buf.String(), "\n")
	if len(encoded) >= 2 && encoded[0] == '"' && encoded[len(encoded)-1] == '"' {
		return encoded[1 : len(encoded)-1], nil
	}
	return encoded, nil
}

func genLower(args []string, _ *EvalContext) (string, error) {
	in, err := requireTransformInput("lower", args)
	if err != nil {
		return "", err
	}
	return strings.ToLower(in), nil
}

func genUpper(args []string, _ *EvalContext) (string, error) {
	in, err := requireTransformInput("upper", args)
	if err != nil {
		return "", err
	}
	return strings.ToUpper(in), nil
}
