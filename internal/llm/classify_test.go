package llm

import (
	"context"
	"errors"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/service"
)

func TestClassifyBAMLMessages(t *testing.T) {
	tests := []struct {
		name, message string
		want          error
	}{
		{"throttled", `LLM client "BedrockNovaMicro" failed with status code: RateLimited (429)`, service.ErrThrottled},
		{"denied", `LLM client "BedrockNovaMicro" failed with status code: NotSupported (403) Message: AccessDeniedException`, service.ErrUpstreamRejected},
		{"bad request", `failed with status code: InvalidAuthentication (401)`, service.ErrUpstreamRejected},
		{"server error", "failed with status code: ServerError (500)\nMessage: validationerror finish reason", service.ErrUpstreamUnavailable},
		{"unavailable", `failed with status code: ServiceUnavailable (503)`, service.ErrUpstreamUnavailable},
		{"not found", "failed with status code: Unspecified error code: 404\nMessage: timeout connection reset", service.ErrUpstreamRejected},
		{"request error", "failed with status code: Unspecified error code: 424\nMessage: finish reason validationerror", service.ErrUpstreamRejected},
		{"request timeout", `failed with status code: Unspecified error code: 408`, service.ErrUpstreamUnavailable},
		{"malformed success", `failed with status code: Unspecified error code: 200`, service.ErrInvalidOutput},
		{"bad response", `failed with status code: BadResponse 200`, service.ErrInvalidOutput},
		{"bad response synthetic code", `failed with status code: BadResponse 2`, service.ErrInvalidOutput},
		{"anthropic no text", "failed with status code: Unspecified error code: 2\nMessage: Anthropic response contains no text", service.ErrInvalidOutput},
		{"diagnostic text in response", "failed with status code: Unspecified error code: 503\nMessage: Anthropic response contains no text", service.ErrUpstreamUnavailable},
		{"anthropic diagnostic in body", "failed with status code: Unspecified error code: 2\nMessage: DispatchFailure\nMessage: Anthropic response contains no text", service.ErrUpstreamUnavailable},
		{"empty response", `failed with status code: BadResponse 204`, service.ErrInvalidOutput},
		{"bad request response", `failed with status code: BadResponse 404`, service.ErrUpstreamRejected},
		{"client error boundary", `failed with status code: Unspecified error code: 20`, nil},
		{"parse", "Parsing error: Failed to parse LLM response: Missing required field: student_id", service.ErrInvalidOutput},
		{"parse with status text", "Parsing error: Missing required field\nRaw Response: failed with status code: ServerError (500)", service.ErrInvalidOutput},
		{"finish reason", "Finish reason error: disallowed finish reason\nFinish Reason: max_tokens", service.ErrInvalidOutput},
		{"dispatch", "failed with status code: Unspecified error code: 2 Message: DispatchFailure", service.ErrUpstreamUnavailable},
		{"transport", "DispatchFailure(connection closed)", service.ErrUpstreamUnavailable},
		{"timeout", `LLM client "BedrockNovaMicro" timed out: request deadline elapsed`, service.ErrUpstreamUnavailable},
		{"exception", "upstream error\n    source: ThrottlingException(", service.ErrThrottled},
		{"raw keywords", "unrecognized upstream error\nRaw Response: timeout connection reset validationerror finish reason", nil},
		{"abort", "AbortError: 2 failed attempts", nil},
		{"unknown", "unrecognized upstream error", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := errors.New(tt.message)
			err := classify(original)
			if !errors.Is(err, original) {
				t.Fatalf("original error lost: %v", err)
			}
			if tt.want == nil {
				if errors.Unwrap(err) != nil || err.Error() != original.Error() {
					t.Fatalf("unclassified error changed: %v", err)
				}
				return
			}
			if !errors.Is(err, tt.want) || !errors.Is(err, service.ErrUpstream) {
				t.Fatalf("error = %v, want %v wrapping ErrUpstream", err, tt.want)
			}
			for _, other := range []error{service.ErrThrottled, service.ErrUpstreamRejected, service.ErrUpstreamUnavailable, service.ErrInvalidOutput} {
				if !errors.Is(other, tt.want) && errors.Is(err, other) {
					t.Fatalf("error also matches %v", other)
				}
			}
		})
	}
	if classify(nil) != nil {
		t.Fatal("nil error changed")
	}
	for _, err := range []error{context.Canceled, context.DeadlineExceeded} {
		if !errors.Is(classify(err), err) {
			t.Fatalf("context error changed: %v", err)
		}
	}
}

func TestClassifyUpstreamErrorDetails(t *testing.T) {
	tests := []struct {
		name, message, reason, exception string
		wantClass                        error
		status                           int
	}{
		{"internal server exception", "failed with status code: ServerError (500)\nMessage: ServiceError(\n    source: InternalServerException(SECRET)\n)", "", "InternalServerException", service.ErrUpstreamUnavailable, 0},
		{"model error exception", "failed with status code: Unspecified error code: 424\nMessage: ServiceError(\n    source: ModelErrorException(SECRET)\n)", "", "ModelErrorException", service.ErrUpstreamRejected, 0},
		{"model not ready exception", "failed with status code: Unspecified error code: 429\nMessage: ServiceError(\n    source: ModelNotReadyException(SECRET)\n)", "", "ModelNotReadyException", service.ErrThrottled, 0},
		{"model timeout exception", "failed with status code: Unspecified error code: 408\nMessage: ServiceError(\n    source: ModelTimeoutException(SECRET)\n)", "", "ModelTimeoutException", service.ErrUpstreamUnavailable, 0},
		{"resource not found exception", "failed with status code: Unspecified error code: 404\nMessage: ServiceError(\n    source: ResourceNotFoundException(SECRET)\n)", "", "ResourceNotFoundException", service.ErrUpstreamRejected, 0},
		{"service quota exception", "failed with status code: Unspecified error code: 402\nMessage: ServiceError(\n    source: ServiceQuotaExceededException(SECRET)\n)", "", "ServiceQuotaExceededException", service.ErrUpstreamRejected, 0},
		{"service unavailable exception", "failed with status code: ServiceUnavailable (503)\nMessage: ServiceError(\n    source: ServiceUnavailableException(SECRET)\n)", "", "ServiceUnavailableException", service.ErrUpstreamUnavailable, 0},
		{"bad response synthetic code", "failed with status code: BadResponse 2", service.ReasonUnreadableReply, "", service.ErrInvalidOutput, 0},
		{"anthropic no text", "failed with status code: Unspecified error code: 2\nMessage: Anthropic response contains no text", service.ReasonUnreadableReply, "", service.ErrInvalidOutput, 0},
		{"synthetic code 2 without native detail", "failed with status code: Unspecified error code: 2 Message: DispatchFailure", "", "", service.ErrUpstreamUnavailable, 0},
		{"unknown serviceerror ignores body source", "failed with status code: InvalidAuthentication (401)\nMessage: ServiceError(\n    source: Unhandled(\n    source: AccessDeniedException(\n))", "", "", service.ErrUpstreamRejected, 401},
		{"provider text mentions finish reason error", "failed with status code: ServerError (500)\nMessage: provider reply\nFinish reason error: length", "", "", service.ErrUpstreamUnavailable, 500},
		{"provider text mentions credentialsnotloaded", "failed with status code: ServerError (500)\nMessage: provider reply\n    source: CredentialsNotLoaded(SECRET)", "", "", service.ErrUpstreamUnavailable, 500},
		{"provider text mentions exception name", "failed with status code: InvalidAuthentication (401)\nMessage: provider reply\n    source: AccessDeniedException(SECRET)", "", "", service.ErrUpstreamRejected, 401},
		{"provider text mentions dispatchfailure", "failed with status code: ServerError (500)\nMessage: provider reply\nMessage: DispatchFailure(", "", "", service.ErrUpstreamUnavailable, 500},
		{"missing aws profile", "LLM client \"Planner\" failed with status code: Unspecified error code: 2\nMessage: DispatchFailure(\n    DispatchFailure {\n        source: ConnectorError {\n            kind: Other(\n                None,\n            ),\n            source: InvalidConfiguration(\n                InvalidConfiguration {\n                    message: \"profile was not found\",\n                },\n            ),\n            connection: Unknown,\n        },\n    },\n)", service.ReasonCredentials, "", service.ErrUpstreamUnavailable, 0},
		{"failed aws credential provider", "LLM client \"Planner\" failed with status code: Unspecified error code: 2\nMessage: DispatchFailure(\n    DispatchFailure {\n        source: ConnectorError {\n            kind: Other(\n                None,\n            ),\n            source: ProviderError(\n                ProviderError {\n                    source: Os {\n                        code: 2,\n                        kind: NotFound,\n                        message: \"No such file or directory\",\n                    },\n                },\n            ),\n            connection: Unknown,\n        },\n    },\n)", service.ReasonCredentials, "", service.ErrUpstreamUnavailable, 0},
		{"slow aws credential process", "LLM client \"Planner\" failed with status code: Unspecified error code: 2\nMessage: DispatchFailure(\n    DispatchFailure {\n        source: ConnectorError {\n            kind: Other(\n                None,\n            ),\n            source: TimedOutError(\n                5s,\n            ),\n            connection: Unknown,\n        },\n    },\n)", service.ReasonCredentials, "", service.ErrUpstreamUnavailable, 0},
		{"refused bedrock stays connection", "LLM client \"Planner\" failed with status code: ServiceUnavailable (503)\nMessage: DispatchFailure(\n    DispatchFailure {\n        source: ConnectorError {\n            kind: Io,\n            source: CallError {\n                kind: Io,\n                message: \"an i/o error occurred\",\n                source: Some(\n                    reqwest::Error {\n                        kind: Request,\n                    },\n                ),\n            },\n            connection: Unknown,\n        },\n    },\n)", service.ReasonConnection, "", service.ErrUpstreamUnavailable, 0},
		{"native client connect timeout", `LLM client "Planner" timed out: Request timed out`, service.ReasonConnection, "", service.ErrUpstreamUnavailable, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := errors.New(tt.message)
			err := classify(original)
			var upstream *service.UpstreamError
			if !errors.As(err, &upstream) {
				t.Fatalf("classify returned %T, want *service.UpstreamError", err)
			}
			if !errors.Is(err, tt.wantClass) || !errors.Is(err, service.ErrUpstream) || !errors.Is(err, original) {
				t.Fatalf("errors.Is broken for %v", err)
			}
			if want := tt.wantClass.Error() + ": " + original.Error(); err.Error() != want {
				t.Fatalf("Error() = %q, want %q", err.Error(), want)
			}
			if upstream.Reason != tt.reason || upstream.Exception != tt.exception || upstream.Status != tt.status {
				t.Fatalf("got reason=%q exception=%q status=%d; want %q %q %d", upstream.Reason, upstream.Exception, upstream.Status, tt.reason, tt.exception, tt.status)
			}
		})
	}
}

// Only a reply that the model wrote and that cannot be used is worth a second call.
func TestClassifyRepeatable(t *testing.T) {
	for message, want := range map[string]bool{
		"Parsing error: failed\nPrompt: p\nRaw Response: Sorry, no":                                                     true,
		"Parsing error: failed\nPrompt: p\nRaw Response: ":                                                              false,
		"Parsing error: failed\nPrompt: p\nRaw Response: \n ":                                                           false,
		"Finish reason error: not allowed\nPrompt: p\nRaw Response: {\"items\":[\nFinish Reason: length":                true,
		"Finish reason error: not allowed\nPrompt: p\nRaw Response: {\"items\":[\nFinish Reason: max_tokens":            true,
		"Finish reason error: not allowed\nPrompt: p\nRaw Response: \nFinish Reason: length":                            false,
		"Finish reason error: not allowed\nPrompt: p\nRaw Response: {\"items\":[\nFinish Reason: content_filter":        false,
		"Finish reason error: not allowed\nPrompt: p\nRaw Response: {\"items\":[\nFinish Reason: refusal":               false,
		"failed with status code: Unspecified error code: 2\nMessage: Anthropic response contains no text":              false,
		"failed with status code: BadResponse 2":                                                                        false,
		"failed with status code: Unspecified error code: 200":                                                          false,
		"failed with status code: Unspecified error code: 200\nRaw Response: text":                                      false,
		"failed with status code: Unspecified error code: 400":                                                          false,
		"failed with status code: Unspecified error code: 429":                                                          false,
		"failed with status code: ServerError (500)":                                                                    false,
		"failed with status code: Unspecified error code: 2\nMessage: reqwest::Error { kind: Request, source: SECRET }": false,
	} {
		var upstream *service.UpstreamError
		if err := classify(errors.New(message)); !errors.As(err, &upstream) || upstream.Repeatable != want {
			t.Errorf("%q: %+v, want repeatable %t", message, upstream, want)
		}
	}
}
