package accounttest

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

// CapabilityGradingMaxChars mirrors Cockpit Tools' 64 KiB UTF-16 grading cap.
const CapabilityGradingMaxChars = 64 * 1024

var (
	codeFenceRegex    = regexp.MustCompile(`(?is)^` + "```" + `(?:json)?\s*\n?([\s\S]*?)\n?` + "```" + `$`)
	bulletLineRegex   = regexp.MustCompile(`(?m)^[ \t]*\*[^*\r\n][^\r\n]*$|^[ \t]*-[^\r\n]*$`)
	choiceAnswerRegex = regexp.MustCompile(`(?im)^Answer:[ \t]*([A-F])[ \t]*\r?$`)
	boldIntegerRegex  = regexp.MustCompile(`\*\*([0-9]{1,6})\*\*\s*[.!]?\s*$`)
)

type strictJSONParser struct {
	text   []rune
	offset int
}

func parseExactJSON(text string) (any, error) {
	p := &strictJSONParser{text: []rune(text)}
	p.skipWhitespace()
	value, err := p.parseValue(0)
	if err != nil {
		return nil, err
	}
	p.skipWhitespace()
	if p.offset != len(p.text) {
		return nil, errors.New("invalid exact JSON")
	}
	return value, nil
}

func (p *strictJSONParser) skipWhitespace() {
	for p.offset < len(p.text) {
		switch p.text[p.offset] {
		case '\t', '\n', '\r', ' ':
			p.offset++
		default:
			return
		}
	}
}

func (p *strictJSONParser) parseString() (string, error) {
	if p.offset >= len(p.text) || p.text[p.offset] != '"' {
		return "", errors.New("invalid exact JSON")
	}
	start := p.offset
	p.offset++
	for p.offset < len(p.text) {
		ch := p.text[p.offset]
		p.offset++
		if ch == '\\' {
			if p.offset >= len(p.text) {
				return "", errors.New("invalid exact JSON")
			}
			p.offset++
		} else if ch == '"' {
			var decoded string
			if err := json.Unmarshal([]byte(string(p.text[start:p.offset])), &decoded); err != nil {
				return "", errors.New("invalid exact JSON")
			}
			return decoded, nil
		}
	}
	return "", errors.New("invalid exact JSON")
}

func (p *strictJSONParser) parseValue(depth int) (any, error) {
	if depth > 64 {
		return nil, errors.New("invalid exact JSON")
	}
	p.skipWhitespace()
	if p.offset >= len(p.text) {
		return nil, errors.New("invalid exact JSON")
	}
	ch := p.text[p.offset]
	switch {
	case ch == '"':
		return p.parseString()
	case ch == '{' || ch == '[':
		object := ch == '{'
		closeCh := ']'
		if object {
			closeCh = '}'
		}
		p.offset++
		p.skipWhitespace()
		result := map[string]any{}
		items := []any{}
		keys := map[string]bool{}
		if p.offset < len(p.text) && p.text[p.offset] == closeCh {
			p.offset++
			if object {
				return result, nil
			}
			return items, nil
		}
		for p.offset < len(p.text) {
			p.skipWhitespace()
			key := ""
			if object {
				var err error
				key, err = p.parseString()
				if err != nil {
					return nil, err
				}
				if keys[key] {
					return nil, errors.New("duplicate key")
				}
				keys[key] = true
				p.skipWhitespace()
				if p.offset >= len(p.text) || p.text[p.offset] != ':' {
					return nil, errors.New("invalid exact JSON")
				}
				p.offset++
			}
			item, err := p.parseValue(depth + 1)
			if err != nil {
				return nil, err
			}
			if object {
				result[key] = item
			} else {
				items = append(items, item)
			}
			p.skipWhitespace()
			if p.offset >= len(p.text) {
				return nil, errors.New("invalid exact JSON")
			}
			delimiter := p.text[p.offset]
			p.offset++
			if delimiter == closeCh {
				if object {
					return result, nil
				}
				return items, nil
			}
			if delimiter != ',' {
				return nil, errors.New("invalid exact JSON")
			}
		}
		return nil, errors.New("invalid exact JSON")
	case ch == 't':
		if p.consumeLiteral("true") {
			return true, nil
		}
		return nil, errors.New("invalid exact JSON")
	case ch == 'f':
		if p.consumeLiteral("false") {
			return false, nil
		}
		return nil, errors.New("invalid exact JSON")
	case ch == 'n':
		if p.consumeLiteral("null") {
			return nil, nil
		}
		return nil, errors.New("invalid exact JSON")
	default:
		return p.parseNumber()
	}
}

func (p *strictJSONParser) consumeLiteral(literal string) bool {
	runes := []rune(literal)
	if p.offset+len(runes) > len(p.text) {
		return false
	}
	for i, r := range runes {
		if p.text[p.offset+i] != r {
			return false
		}
	}
	p.offset += len(runes)
	return true
}

func (p *strictJSONParser) parseNumber() (any, error) {
	rest := string(p.text[p.offset:])
	length := jsonNumberPrefixLength(rest)
	if length == 0 {
		return nil, errors.New("invalid exact JSON")
	}
	token := rest[:length]
	p.offset += length
	parsed, err := strconv.ParseFloat(token, 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return nil, errors.New("invalid exact JSON")
	}
	if canonicalDecimal(token) != canonicalDecimal(jsNumberString(parsed)) {
		return nil, errors.New("lossy number")
	}
	return parsed, nil
}

func jsonNumberPrefixLength(text string) int {
	i := 0
	if i < len(text) && text[i] == '-' {
		i++
	}
	if i >= len(text) {
		return 0
	}
	if text[i] == '0' {
		i++
	} else if text[i] >= '1' && text[i] <= '9' {
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			i++
		}
	} else {
		return 0
	}
	if i < len(text) && text[i] == '.' {
		j := i + 1
		for j < len(text) && text[j] >= '0' && text[j] <= '9' {
			j++
		}
		if j == i+1 {
			return 0
		}
		i = j
	}
	if i < len(text) && (text[i] == 'e' || text[i] == 'E') {
		j := i + 1
		if j < len(text) && (text[j] == '+' || text[j] == '-') {
			j++
		}
		k := j
		for k < len(text) && text[k] >= '0' && text[k] <= '9' {
			k++
		}
		if k == j {
			return 0
		}
		i = k
	}
	return i
}

func jsNumberString(value float64) string {
	if value == 0 {
		return "0"
	}
	if math.Trunc(value) == value && math.Abs(value) < 1e21 {
		return strconv.FormatFloat(value, 'f', -1, 64)
	}
	return strconv.FormatFloat(value, 'g', -1, 64)
}

func canonicalDecimal(token string) string {
	lower := strings.ToLower(token)
	coefficient := lower
	exponent := "0"
	if idx := strings.IndexByte(lower, 'e'); idx >= 0 {
		coefficient = lower[:idx]
		exponent = lower[idx+1:]
	}
	negative := strings.HasPrefix(coefficient, "-")
	coefficient = strings.TrimPrefix(coefficient, "-")
	whole := coefficient
	fraction := ""
	if idx := strings.IndexByte(coefficient, '.'); idx >= 0 {
		whole = coefficient[:idx]
		fraction = coefficient[idx+1:]
	}
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0"
	}
	end := len(digits)
	for end > 0 && digits[end-1] == '0' {
		end--
	}
	expValue, err := strconv.ParseInt(exponent, 10, 64)
	if err != nil {
		expValue = 0
	}
	power := expValue - int64(len(fraction)) + int64(len(digits)) - int64(end)
	digits = digits[:end]
	prefix := ""
	if negative {
		prefix = "-"
	}
	return prefix + digits + "e" + strconv.FormatInt(power, 10)
}

func jsJSONStringify(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		if v {
			return "true"
		}
		return "false"
	case float64:
		return jsNumberString(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case string:
		encoded, _ := json.Marshal(v)
		return string(encoded)
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = jsJSONStringify(item)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case []string:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = jsJSONStringify(item)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		// JS object key order follows insertion; catalog field order is provided by checks anyway.
		sortStrings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, jsJSONStringify(key)+":"+jsJSONStringify(v[key]))
		}
		return "{" + strings.Join(parts, ",") + "}"
	default:
		encoded, _ := json.Marshal(v)
		return string(encoded)
	}
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func exactJSONEqual(actual any, expected any) bool {
	if actual == nil || expected == nil {
		return actual == nil && expected == nil
	}
	switch exp := expected.(type) {
	case bool:
		act, ok := actual.(bool)
		return ok && act == exp
	case float64:
		act, ok := actual.(float64)
		return ok && act == exp
	case string:
		act, ok := actual.(string)
		return ok && act == exp
	case []any:
		act, ok := actual.([]any)
		if !ok || len(act) != len(exp) {
			return false
		}
		for i := range exp {
			if !exactJSONEqual(act[i], exp[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		act, ok := actual.(map[string]any)
		if !ok || len(act) != len(exp) {
			return false
		}
		for key, value := range exp {
			other, exists := act[key]
			if !exists || !exactJSONEqual(other, value) {
				return false
			}
		}
		return true
	default:
		// JSON-decoded expected values and catalog literals (int/[]string) can differ in Go types.
		normalizedExpected, err := normalizeJSONValue(expected)
		if err != nil {
			return false
		}
		return exactJSONEqual(actual, normalizedExpected)
	}
}

func normalizeJSONValue(value any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

type capabilityRuleEvaluation struct {
	valid        bool
	formatPassed *bool
	answerValid  *bool
	checks       []CapabilityScoreCheck
}

func capabilityRuleDimension(kind string) string {
	switch kind {
	case "json", "noComma", "bullets", "placeholders":
		return "format"
	default:
		return "answer"
	}
}

func stringPtr(value string) *string { return &value }

func evaluateCapabilityRule(rule CapabilityRule, reply string) capabilityRuleEvaluation {
	dimension := capabilityRuleDimension(rule.Kind)
	evaluation := capabilityRuleEvaluation{valid: true, checks: []CapabilityScoreCheck{}}
	switch rule.Kind {
	case "jsonFields":
		var parsed any
		if value, err := parseExactJSON(strings.TrimSpace(reply)); err == nil {
			parsed = value
		}
		object, isObject := parsed.(map[string]any)
		names := make([]string, len(rule.Fields))
		for i, field := range rule.Fields {
			names[i] = field.Name
		}
		formatPassed := isObject && len(object) == len(names)
		if formatPassed {
			for _, name := range names {
				if _, ok := object[name]; !ok {
					formatPassed = false
					break
				}
			}
		}
		evaluation.valid = formatPassed
		evaluation.formatPassed = &formatPassed
		answerValid := isObject
		evaluation.answerValid = &answerValid
		for _, field := range rule.Fields {
			check := CapabilityScoreCheck{
				Kind:      rule.Kind,
				Dimension: "answer",
				Field:     field.Name,
				Expected:  stringPtr(jsJSONStringify(field.Value)),
				Passed:    false,
			}
			if isObject {
				if actual, exists := object[field.Name]; exists {
					check.Actual = stringPtr(jsJSONStringify(actual))
					check.Passed = exactJSONEqual(actual, field.Value)
				}
			}
			evaluation.checks = append(evaluation.checks, check)
		}
		return evaluation
	case "json":
		body := strings.TrimSpace(reply)
		if match := codeFenceRegex.FindStringSubmatch(body); len(match) == 2 {
			body = strings.TrimSpace(match[1])
		}
		passed := false
		var parsed any
		if err := json.Unmarshal([]byte(body), &parsed); err == nil {
			passed = true
		}
		evaluation.checks = append(evaluation.checks, CapabilityScoreCheck{
			Kind: rule.Kind, Dimension: dimension, Passed: passed,
		})
	case "noComma":
		passed := !strings.Contains(reply, ",")
		evaluation.checks = append(evaluation.checks, CapabilityScoreCheck{
			Kind: rule.Kind, Dimension: dimension, Passed: passed,
		})
	case "bullets":
		actual := len(bulletLineRegex.FindAllStringIndex(reply, -1))
		expected := rule.Count
		count := rule.Count
		evaluation.checks = append(evaluation.checks, CapabilityScoreCheck{
			Kind: rule.Kind, Dimension: dimension, Passed: actual == expected,
			Count: &count, Expected: stringPtr(strconv.Itoa(expected)), Actual: stringPtr(strconv.Itoa(actual)),
		})
	case "placeholders":
		opened := false
		count := 0
		for _, ch := range reply {
			switch {
			case ch == '\n' || ch == '\r':
				opened = false
			case ch == '[':
				opened = true
			case ch == ']' && opened:
				count++
				opened = false
			}
		}
		expected := rule.Count
		ruleCount := rule.Count
		evaluation.checks = append(evaluation.checks, CapabilityScoreCheck{
			Kind: rule.Kind, Dimension: dimension, Passed: count >= rule.Count,
			Count: &ruleCount, Expected: stringPtr(strconv.Itoa(expected)), Actual: stringPtr(strconv.Itoa(count)),
		})
	case "choice":
		matches := choiceAnswerRegex.FindAllStringSubmatchIndex(reply, -1)
		valid := len(matches) == 1
		actual := ""
		if valid {
			end := matches[0][1]
			if strings.TrimSpace(reply[end:]) != "" {
				valid = false
			} else {
				actual = strings.ToUpper(reply[matches[0][2]:matches[0][3]])
			}
		}
		actualPtr := (*string)(nil)
		if valid {
			actualPtr = stringPtr(actual)
		}
		check := CapabilityScoreCheck{
			Kind: rule.Kind, Dimension: dimension, Passed: valid && actual == rule.Answer,
			Expected: stringPtr(rule.Answer), Actual: actualPtr,
		}
		evaluation.valid = valid
		evaluation.checks = append(evaluation.checks, check)
	case "boldInteger":
		match := boldIntegerRegex.FindStringSubmatch(reply)
		valid := match != nil
		actual := ""
		actualPtr := (*string)(nil)
		if valid {
			parsed, err := strconv.Atoi(match[1])
			if err == nil {
				actual = strconv.Itoa(parsed)
				actualPtr = stringPtr(actual)
			} else {
				valid = false
				actualPtr = nil
			}
		}
		check := CapabilityScoreCheck{
			Kind: rule.Kind, Dimension: dimension, Passed: valid && actual == rule.Answer,
			Expected: stringPtr(rule.Answer), Actual: actualPtr,
		}
		evaluation.valid = valid
		evaluation.checks = append(evaluation.checks, check)
	case "solution":
		start := strings.Index(reply, "<solution>")
		end := strings.Index(reply, "</solution>")
		valid := start >= 0 && end > start &&
			start == strings.LastIndex(reply, "<solution>") &&
			end == strings.LastIndex(reply, "</solution>") &&
			strings.TrimSpace(reply[end+len("</solution>"):]) == ""
		answers := []string{}
		if valid {
			raw := reply[start+len("<solution>") : end]
			parts := strings.Split(raw, ",")
			answers = make([]string, len(parts))
			for i, part := range parts {
				answers[i] = strings.TrimSpace(part)
			}
			if len(answers) != len(rule.Answers) {
				valid = false
			} else {
				for _, answer := range answers {
					if answer == "" {
						valid = false
						break
					}
				}
			}
		}
		normalize := func(word string) string {
			word = strings.ToLower(word)
			word = strings.ReplaceAll(word, "-", " ")
			return strings.Join(strings.Fields(word), " ")
		}
		evaluation.valid = valid
		for i, expected := range rule.Answers {
			check := CapabilityScoreCheck{
				Kind: rule.Kind, Dimension: dimension,
				Expected: stringPtr(expected), Passed: false,
			}
			if valid && i < len(answers) {
				check.Actual = stringPtr(answers[i])
				check.Passed = normalize(answers[i]) == normalize(expected)
			}
			evaluation.checks = append(evaluation.checks, check)
		}
		return evaluation
	default:
		evaluation.valid = false
		evaluation.checks = append(evaluation.checks, CapabilityScoreCheck{
			Kind: rule.Kind, Dimension: dimension, Passed: false,
		})
	}
	return evaluation
}

// GradeCapabilityReply ports Cockpit Tools' pelicanScoring.ts exactly.
func GradeCapabilityReply(entry CapabilityCatalogCase, reply string) *CapabilityScore {
	if len(entry.Rules) == 0 {
		return nil
	}
	base := &CapabilityScore{
		Version: entry.GraderVersion,
		Format:  nil,
		Answer:  nil,
		Status:  "failed",
		Passed:  0,
		Total:   0,
		Checks:  []CapabilityScoreCheck{},
	}
	if utf16Length(reply) > CapabilityGradingMaxChars {
		base.Status = "tooLong"
		return base
	}
	evaluations := make([]capabilityRuleEvaluation, len(entry.Rules))
	checks := []CapabilityScoreCheck{}
	anyInvalid := false
	allFormatPassed := true
	allAnswerValid := true
	for i, rule := range entry.Rules {
		evaluation := evaluateCapabilityRule(rule, reply)
		evaluations[i] = evaluation
		if !evaluation.valid {
			anyInvalid = true
		}
		if evaluation.formatPassed != nil {
			allFormatPassed = allFormatPassed && *evaluation.formatPassed
		} else {
			allFormatPassed = allFormatPassed && evaluation.valid
		}
		if evaluation.answerValid != nil {
			allAnswerValid = allAnswerValid && *evaluation.answerValid
		} else {
			allAnswerValid = allAnswerValid && evaluation.valid
		}
		checks = append(checks, evaluation.checks...)
	}
	if strings.TrimSpace(reply) == "" {
		for i := range checks {
			checks[i].Passed = false
		}
	}
	passed := 0
	for _, check := range checks {
		if check.Passed {
			passed++
		}
	}
	status := "failed"
	switch {
	case anyInvalid:
		status = "invalid"
	case passed == len(checks):
		status = "passed"
	case passed > 0:
		status = "partial"
	}
	formatChecks := []CapabilityScoreCheck{}
	answerChecks := []CapabilityScoreCheck{}
	for _, check := range checks {
		if check.Dimension == "format" {
			formatChecks = append(formatChecks, check)
		} else {
			answerChecks = append(answerChecks, check)
		}
	}
	formatPassed := true
	for _, check := range formatChecks {
		if !check.Passed {
			formatPassed = false
			break
		}
	}
	format := "failed"
	if strings.TrimSpace(reply) != "" && allFormatPassed && formatPassed {
		format = "passed"
	}
	answerPassedCount := 0
	for _, check := range answerChecks {
		if check.Passed {
			answerPassedCount++
		}
	}
	var answerPtr *string
	if len(answerChecks) > 0 {
		answerStatus := "failed"
		switch {
		case !allAnswerValid:
			answerStatus = "unavailable"
		case answerPassedCount == len(answerChecks):
			answerStatus = "passed"
		case answerPassedCount > 0:
			answerStatus = "partial"
		}
		answerPtr = stringPtr(answerStatus)
	}
	base.Status = status
	base.Passed = passed
	base.Total = len(checks)
	base.Checks = checks
	base.Format = stringPtr(format)
	base.Answer = answerPtr
	return base
}

func utf16Length(text string) int {
	length := 0
	for _, r := range text {
		length += utf16.RuneLen(r)
	}
	return length
}
