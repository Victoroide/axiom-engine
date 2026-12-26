package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/Victoroide/axiom-engine/internal/llm"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// runCheckModel makes the hardest single model call that the curriculum needs and
// writes one line about it. It exports no traces.
func runCheckModel(args []string, stdout io.Writer) (err error) {
	cfg, logger, err := startStdio("check-model", args)
	described := false
	defer func() {
		// The line on standard output describes the failure of a call.
		if err != nil && !described {
			logger.Error("server.failed", "error", err)
		}
	}()
	if err != nil {
		return err
	}
	curriculum, err := loadServingCurriculum(cfg)
	if err != nil {
		return err
	}
	reasoning := service.NewReasoningServiceWithCurriculum(curriculum, llm.NewForVersion(buildVersion(), cfg.LLM), service.Options{PromptBudget: cfg.PromptBudget, LLMTimeout: cfg.LLMTimeout, MaxFailedTopics: cfg.MaxFailedTopics, Logger: logger})
	call, err := reasoning.HardestCall(context.Background())
	if err != nil {
		return err
	}
	if call == nil {
		_, err := fmt.Fprintln(stdout, `{"outcome":"not_needed"}`)
		return err
	}
	check, callErr := call.CheckCall(context.Background())
	check.Provider, check.Model = cfg.LLM.Provider, cfg.LLM.Model
	check.TimeoutSeconds, check.MaxOutputTokens = cfg.LLMTimeout.Seconds(), cfg.LLM.OutputTokens()
	// Without the line, the record names only this error, never one of the provider.
	if err := json.NewEncoder(stdout).Encode(check); err != nil {
		return err
	}
	described = true
	return callErr
}
