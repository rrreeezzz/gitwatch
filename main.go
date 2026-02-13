package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/gen2brain/beeep"
	"github.com/xanzy/go-gitlab"
)

const (
	defaultGitLabURL      = "https://gitlab.com"
	defaultPollingSeconds = 60
	stateFile             = ".gitwatch_state.json"
)

// State tracks which MRs have already been notified
type State struct {
	KnownApprovals map[string]bool `json:"known_approvals"` // Key: "projectID:mrIID"
}

func main() {
	// Get configuration from environment variables
	gitlabToken := os.Getenv("GITLAB_TOKEN")
	if gitlabToken == "" {
		fmt.Println("❌ Error: GITLAB_TOKEN environment variable is required")
		fmt.Println("   Set it with: export GITLAB_TOKEN='your-token-here'")
		os.Exit(1)
	}

	gitlabURL := os.Getenv("GITLAB_URL")
	if gitlabURL == "" {
		gitlabURL = defaultGitLabURL
	}

	fmt.Printf("🔭 Watching for MR approvals across all projects (polling every %d seconds)...\n", defaultPollingSeconds)

	// Load persistent state
	state := loadState()

	// Create GitLab client
	git, err := gitlab.NewClient(gitlabToken, gitlab.WithBaseURL(gitlabURL))
	if err != nil {
		fmt.Printf("❌ Error creating GitLab client: %v\n", err)
		os.Exit(1)
	}

	for {
		checkMergeRequests(git, state)
		saveState(state)
		time.Sleep(defaultPollingSeconds * time.Second)
	}
}

func checkMergeRequests(git *gitlab.Client, state *State) {
	// Get all open MRs created by the authenticated user across all projects
	opts := &gitlab.ListMergeRequestsOptions{
		State: gitlab.Ptr("opened"),
		Scope: gitlab.Ptr("created_by_me"),
		ListOptions: gitlab.ListOptions{
			PerPage: 100,
		},
	}

	mrs, resp, err := git.MergeRequests.ListMergeRequests(opts)
	if err != nil {
		fmt.Printf("⚠️  Error fetching merge requests: %v\n", err)
		return
	}

	if resp.StatusCode != 200 {
		fmt.Printf("⚠️  Unexpected status code: %d\n", resp.StatusCode)
		return
	}

	// Check each MR for approvals
	for _, mr := range mrs {
		mrKey := fmt.Sprintf("%d:%d", mr.ProjectID, mr.IID)

		// Get approval status
		approvals, _, err := git.MergeRequestApprovals.GetConfiguration(mr.ProjectID, mr.IID)
		if err != nil {
			fmt.Printf("⚠️  Error checking approvals for MR !%d in project %d: %v\n", mr.IID, mr.ProjectID, err)
			continue
		}

		// Check if MR has been approved
		isApproved := len(approvals.ApprovedBy) > 0

		if isApproved && !state.KnownApprovals[mrKey] {
			// New approval! Send notification
			projectPath := mr.References.Full[:len(mr.References.Full)-len(fmt.Sprintf("!%d", mr.IID))-1]
			msg := fmt.Sprintf("%s !%d '%s' has been approved!", projectPath, mr.IID, mr.Title)
			fmt.Println("🚀 " + msg)

			err := beeep.Notify("GitLab Approval", msg, "")
			if err != nil {
				fmt.Printf("⚠️  Error sending notification: %v\n", err)
			}

			state.KnownApprovals[mrKey] = true
		}
	}
}

func loadState() *State {
	state := &State{
		KnownApprovals: make(map[string]bool),
	}

	data, err := os.ReadFile(stateFile)
	if err != nil {
		// File doesn't exist yet, that's okay
		return state
	}

	err = json.Unmarshal(data, state)
	if err != nil {
		fmt.Printf("⚠️  Error loading state file: %v\n", err)
		return state
	}

	return state
}

func saveState(state *State) {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		fmt.Printf("⚠️  Error marshaling state: %v\n", err)
		return
	}

	err = os.WriteFile(stateFile, data, 0644)
	if err != nil {
		fmt.Printf("⚠️  Error saving state file: %v\n", err)
	}
}
