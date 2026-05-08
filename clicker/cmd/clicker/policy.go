package main

import (
	"encoding/json"
	"fmt"
	"os"
)

type actionPolicy struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

func checkActionPolicy(toolName string) error {
	if actionPolicyPath == "" {
		return nil
	}
	data, err := os.ReadFile(actionPolicyPath)
	if err != nil {
		return err
	}
	var policy actionPolicy
	if err := json.Unmarshal(data, &policy); err != nil {
		return err
	}
	for _, denied := range policy.Deny {
		if denied == toolName {
			return fmt.Errorf("action denied by policy: %s", toolName)
		}
	}
	if len(policy.Allow) == 0 {
		return nil
	}
	for _, allowed := range policy.Allow {
		if allowed == toolName {
			return nil
		}
	}
	return fmt.Errorf("action not allowed by policy: %s", toolName)
}
