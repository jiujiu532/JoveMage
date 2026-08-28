package chatgpt

import (
	"bytes"
	"context"
	"crypto/sha3"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

const (
	// requirementsTokenPrefix 对应 Python build_legacy_requirements_token 的 "gAAAAAC"。
	requirementsTokenPrefix = "gAAAAAC"
	// proofTokenPrefix 对应 Python build_proof_token 的 "gAAAAAB"。
	proofTokenPrefix = "gAAAAAB"
	// defaultPoWLimit 与 Python _pow_generate 的默认 500000 一致。
	defaultPoWLimit = 500000
	// legacyParseTime 是 Python _legacy_parse_time 的确定性占位（仅影响 p token 内容，
	// 不影响 PoW 有效性判定）。
	legacyParseTime = "Thu Aug 28 2026 12:00:00 GMT-0500 (Eastern Standard Time)"
)

// PoWPort 计算 chat-requirements 需要的 proof-of-work token。
//
// 本 slice 提供 SHA3-512 参考实现（与 Python utils.pow 的 _pow_generate 逐字节对齐）。
// 真实浏览器指纹采集的多样性属于 Camoufox/Patchright 范围，不在本 slice。
type PoWPort interface {
	SolveProof(ctx context.Context, seed, difficulty, userAgent string) (string, error)
}

// SHA3PoWSolver 是与 Python utils.pow._pow_generate 等价的本地 PoW 求解器。
type SHA3PoWSolver struct{}

func (SHA3PoWSolver) SolveProof(ctx context.Context, seed, difficulty, userAgent string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	answer, err := solveProof(ctx, seed, difficulty, powConfig(userAgent, nil, ""), defaultPoWLimit)
	if err != nil {
		return "", err
	}
	return proofTokenPrefix + answer, nil
}

// BuildLegacyRequirementsToken 生成 prepare 请求里的 `p` 字段
// （Python build_legacy_requirements_token 的 Go 对应）。
//
// config 使用确定性字段（结构对齐 Python build_pow_config），token 形状与
// 前缀 `gAAAAAC` 保持一致，供本地 fixture 闭环与后续真实接线复用。
func BuildLegacyRequirementsToken(userAgent string, scriptSources []string, dataBuild string) string {
	config := powConfig(userAgent, scriptSources, dataBuild)
	raw, _ := compactJSON(config)
	return requirementsTokenPrefix + base64.StdEncoding.EncodeToString(raw)
}

// BuildProofToken 生成 proof-of-work token（Python build_proof_token 的 Go 对应）。
func BuildProofToken(seed, difficulty, userAgent string, scriptSources []string, dataBuild string) (string, error) {
	answer, err := solveProof(context.Background(), seed, difficulty, powConfig(userAgent, scriptSources, dataBuild), defaultPoWLimit)
	if err != nil {
		return "", err
	}
	return proofTokenPrefix + answer, nil
}

// powConfig 生成与 Python build_pow_config 相同字段顺序/数量的确定性 config。
// 字段 3 与 9 在求解时被 i 与 i>>1 替换，字段 0/2/13/16/17 等保持稳定值。
func powConfig(userAgent string, scriptSources []string, dataBuild string) []any {
	source := DefaultPowScript
	if len(scriptSources) > 0 {
		source = strings.TrimSpace(scriptSources[0])
	}
	if source == "" {
		source = DefaultPowScript
	}
	return []any{
		3000, // 0: sum(SCREEN_RESOLUTIONS) 固定取 1920+1080
		legacyParseTime,
		4294705152,                             // 2
		1,                                      // 3: 求解时替换为 i
		userAgent,                              // 4
		source,                                 // 5: script source
		dataBuild,                              // 6
		"en-US",                                // 7
		"en-US,es-US,en,es",                    // 8
		1,                                      // 9: 求解时替换为 i>>1
		"webdriver-false",                      // 10: navigator key
		"location",                             // 11: document key
		"window",                               // 12: window key
		1000,                                   // 13: perf_now * 1000
		"00000000-0000-4000-8000-000000000000", // 14: uuid
		"",                                     // 15
		8,                                      // 16: cores
		0,                                      // 17
		0, 0, 0, 0, 0, 0,                       // 18-23
		0, // 24: 0=edge/chrome, 1=firefox
	}
}

// solveProof 是 Python utils.pow._pow_generate 的逐字节等价实现。
//
// final_json = static1 + str(i) + static2 + str(i>>1) + static3
// encoded    = base64(final_json)
// digest     = sha3_512(seed_bytes + encoded)
// 命中条件：digest[:diff_len] <= target。
func solveProof(ctx context.Context, seed, difficulty string, config []any, limit int) (string, error) {
	trimmedDifficulty := strings.TrimSpace(difficulty)
	target, err := hex.DecodeString(trimmedDifficulty)
	if err != nil || len(target) == 0 {
		return "", errors.New("invalid proof difficulty")
	}
	diffLen := len(trimmedDifficulty) / 2
	if diffLen <= 0 || diffLen > sha3.New512().Size() {
		return "", errors.New("invalid proof difficulty length")
	}
	seedBytes := []byte(seed)

	part1, _ := compactJSON(config[:3])
	part2, _ := compactJSON(config[4:9])
	part3, _ := compactJSON(config[10:])
	static1 := append(append([]byte(nil), part1[:len(part1)-1]...), ',')
	static2 := append(append(append([]byte(nil), ','), part2[1:len(part2)-1]...), ',')
	static3 := append(append([]byte(nil), ','), part3[1:]...)

	for i := 0; i < limit; i++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var finalJSON bytes.Buffer
		finalJSON.Write(static1)
		finalJSON.WriteString(strconv.Itoa(i))
		finalJSON.Write(static2)
		finalJSON.WriteString(strconv.Itoa(i >> 1))
		finalJSON.Write(static3)
		encoded := base64.StdEncoding.EncodeToString(finalJSON.Bytes())

		hash := sha3.New512()
		_, _ = hash.Write(seedBytes)
		_, _ = hash.Write([]byte(encoded))
		digest := hash.Sum(nil)
		if bytes.Compare(digest[:diffLen], target) <= 0 {
			return encoded, nil
		}
	}
	return "", errors.New("failed to solve proof token: difficulty=" + difficulty)
}

// compactJSON 输出与 Python json.dumps(separators=(",", ":"), ensure_ascii=False)
// 等价的紧凑 JSON（关闭 HTML 转义，剔除末尾换行）。
func compactJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

var (
	_ PoWPort = SHA3PoWSolver{}
)
