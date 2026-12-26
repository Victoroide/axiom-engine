package llm

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Victoroide/axiom-engine/internal/service"
)

var (
	bamlStatus    = regexp.MustCompile(`(?:^|failed with )status code: (?:[a-z]+ \(|unspecified error code: |badresponse )([0-9]+)\b`)
	bamlException = regexp.MustCompile(`(?m)^[ \t]*source: ([a-z]+)\(`)
	// The connection broke after the answer had begun. The second form is Bedrock.
	bamlBroken = regexp.MustCompile(`^message: (?:could not read response body: |responseerror\(\s+responseerror \{\s+source: )reqwest::error `)
)

var bedrockExceptions = map[string]string{
	"accessdeniedexception":         "AccessDeniedException",
	"internalserverexception":       "InternalServerException",
	"modelerrorexception":           "ModelErrorException",
	"modelnotreadyexception":        "ModelNotReadyException",
	"modeltimeoutexception":         "ModelTimeoutException",
	"resourcenotfoundexception":     "ResourceNotFoundException",
	"servicequotaexceededexception": "ServiceQuotaExceededException",
	"serviceunavailableexception":   "ServiceUnavailableException",
	"throttlingexception":           "ThrottlingException",
	"validationexception":           "ValidationException",
}

func classify(err error) error {
	if err == nil {
		return nil
	}
	var read *service.UpstreamError
	if errors.As(err, &read) {
		return err
	}
	message := strings.ToLower(err.Error())
	header, rest, _ := strings.Cut(message, "\n")
	detail, _, _ := strings.Cut(rest, "\n")
	var class error
	var code int
	broken := false
	if status := bamlStatus.FindStringSubmatch(header); len(status) == 2 {
		code, _ = strconv.Atoi(status[1])
		// Bedrock reports the status of the broken answer. A status that names a failure says more.
		broken = code <= 299 && bamlBroken.MatchString(rest)
		switch {
		case code == 429:
			class = service.ErrThrottled
		// The native client also uses code 2 for connection and credential errors.
		case code == 2 && (strings.HasSuffix(status[0], "badresponse 2") || detail == "message: anthropic response contains no text"):
			class = service.ErrInvalidOutput
		case broken, code == 408, code >= 500 && code <= 599, code == 2:
			class = service.ErrUpstreamUnavailable
		case code >= 400 && code <= 499:
			class = service.ErrUpstreamRejected
		case code >= 200 && code <= 299:
			class = service.ErrInvalidOutput
		}
	} else {
		switch {
		case strings.HasPrefix(header, "aborterror"):
			return err
		case strings.HasPrefix(header, "parsing error:"), strings.HasPrefix(header, "finish reason error:"):
			class = service.ErrInvalidOutput
		default:
			if exception := bamlException.FindStringSubmatch(message); len(exception) == 2 {
				switch exception[1] {
				case "throttlingexception", "modelnotreadyexception":
					class = service.ErrThrottled
				case "modeltimeoutexception", "internalserverexception", "serviceunavailableexception":
					class = service.ErrUpstreamUnavailable
				case "validationexception", "accessdeniedexception", "resourcenotfoundexception", "servicequotaexceededexception", "modelerrorexception":
					class = service.ErrUpstreamRejected
				}
			}
			if class == nil && (strings.Contains(header, "dispatchfailure") || strings.Contains(header, "timeout") || strings.Contains(header, "timed out") || strings.Contains(header, "connection refused") || strings.Contains(header, "connection reset")) {
				class = service.ErrUpstreamUnavailable
			}
		}
	}
	if class == nil {
		return err
	}
	failure := &service.UpstreamError{Class: class, Err: err}
	native := broken || strings.HasPrefix(detail, "message: dispatchfailure(") || strings.HasPrefix(detail, "message: reqwest::error ") || strings.HasPrefix(header, `llm client "planner" timed out`)
	sources := bamlException.FindAllStringSubmatch(message, -1)
	switch {
	case strings.HasPrefix(header, "finish reason error:"):
		failure.Reason = service.ReasonUnfinishedReply
		// The last line has the finish reason. The lines before it can hold the reply.
		last := strings.LastIndexByte(message, '\n')
		switch message[last+1:] {
		case "finish reason: length", "finish reason: max_tokens":
			failure.Reason = service.ReasonTokenLimit
			failure.Repeatable = quotesReply(message[:max(last, 0)])
		}
	case errors.Is(class, service.ErrInvalidOutput):
		failure.Reason = service.ReasonUnreadableReply
		failure.Repeatable = strings.HasPrefix(header, "parsing error:") && quotesReply(message)
	case native && slices.ContainsFunc(sources, func(m []string) bool {
		return slices.Contains([]string{"credentialsnotloaded", "invalidconfiguration", "providererror", "timedouterror"}, m[1])
	}):
		failure.Reason = service.ReasonCredentials
	case native:
		failure.Reason = service.ReasonConnection
	case strings.HasPrefix(detail, "message: serviceerror(") && len(sources) > 0 && bedrockExceptions[sources[0][1]] != "":
		failure.Exception = bedrockExceptions[sources[0][1]]
	case code >= 100:
		failure.Status = code
	}
	return failure
}

// cutReply returns the text of a reply that ended at the limit of output tokens.
// The error has its details twice, and each time the reply stands between the
// prompt and the finish reason. A reply can contain the marks too, so the halves
// must be equal, and in one half the first mark counts: no prompt contains it.
func cutReply(message string) string {
	const again = "\n\nDetailed message: "
	if half := max(len(message)-len(again), 0) / 2; message[half:] == again+message[:half] {
		message = message[:half]
	}
	_, text, _ := strings.Cut(message, "\nRaw Response: ")
	return text[:max(strings.LastIndexByte(text, '\n'), 0)]
}

// itemList finds a list for items. One of words is in an item.
var itemList = regexp.MustCompile(`"items"\s*:\s*(\[)\s*(?:\{|$)`)

// maxItemLevels is far above the three levels of an item with links.
const maxItemLevels = 32

// closeItems returns a complete plan with the items of a cut reply before the last
// one that began. The start of an item shows that the one before it is complete.
// It ends at the first text that is not strict JSON.
func closeItems(reply string) string {
	plan, end := "", 0
	// A model can write a draft before its plan. A list in an item is part of that item.
	for _, list := range itemList.FindAllStringSubmatchIndex(reply, -1) {
		if start := list[2]; start >= end {
			kept, read := completeItems(reply[start:])
			plan, end = reply[start:start+kept], start+read
		}
	}
	if plan == "" {
		return ""
	}
	return `{"items":` + plan + "]}"
}

// completeItems returns where the items of a list that are complete end, and how far the
// list was read.
func completeItems(list string) (kept, read int) {
	decoder := json.NewDecoder(strings.NewReader(list))
	kept, complete := 1, 1
	for level := 0; level <= maxItemLevels+1; {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			if level == 1 {
				kept = complete
			}
			level++
		case json.Delim('}'), json.Delim(']'):
			level--
			if level == 1 {
				complete = int(decoder.InputOffset())
			}
		}
		if level == 0 {
			break
		}
	}
	return kept, int(decoder.InputOffset())
}

// quotesReply reports whether an error of the native client ends with a reply
// that has text. An empty reply can be a refusal or used up by reasoning.
func quotesReply(message string) bool {
	const mark = "\nraw response: "
	start := strings.LastIndex(message, mark)
	return start >= 0 && strings.TrimSpace(message[start+len(mark):]) != ""
}
