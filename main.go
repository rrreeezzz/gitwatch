package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/gen2brain/beeep"
	gitlab "gitlab.com/gitlab-org/api/client-go"
)

const (
	defaultGitLabURL      = "https://gitlab.com"
	defaultPollingSeconds = 60
	stateFile             = ".gitwatch_state.json"
)

// State tracks which MRs have already been notified
type State struct {
	KnownApprovals map[string]bool  `json:"known_approvals"`   // Key: "projectID:mrIID"
	LastSeenNoteID map[string]int64 `json:"last_seen_note_id"` // Key: "projectID:mrIID" -> last note ID seen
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

	fmt.Printf("🔭 Watching for MR approvals and comments across all projects (polling every %d seconds)...\n", defaultPollingSeconds)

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
		checkComments(git, state)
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
			// New approval! Send notification with approver names
			projectPath := mr.References.Full[:len(mr.References.Full)-len(fmt.Sprintf("!%d", mr.IID))-1]

			// Get approver usernames
			approverNames := make([]string, 0, len(approvals.ApprovedBy))
			for _, approver := range approvals.ApprovedBy {
				approverNames = append(approverNames, "@"+approver.User.Username)
			}

			var approverList string
			if len(approverNames) == 1 {
				approverList = approverNames[0]
			} else if len(approverNames) == 2 {
				approverList = approverNames[0] + " and " + approverNames[1]
			} else {
				approverList = fmt.Sprintf("%s and %d others", approverNames[0], len(approverNames)-1)
			}

			msg := fmt.Sprintf("%s !%d '%s' has been approved by %s!", projectPath, mr.IID, mr.Title, approverList)
			fmt.Println("🚀 " + msg)

			err := beeep.Notify("GitLab Approval", msg, "")
			if err != nil {
				fmt.Printf("⚠️  Error sending notification: %v\n", err)
			}

			state.KnownApprovals[mrKey] = true
		}
	}
}

func checkComments(git *gitlab.Client, state *State) {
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
		fmt.Printf("⚠️  Error fetching merge requests for comments: %v\n", err)
		return
	}

	if resp.StatusCode != 200 {
		fmt.Printf("⚠️  Unexpected status code for comments: %d\n", resp.StatusCode)
		return
	}

	// Get current user info to filter out own comments
	currentUser, _, err := git.Users.CurrentUser()
	if err != nil {
		fmt.Printf("⚠️  Error fetching current user: %v\n", err)
		return
	}

	// Check each MR for new comments
	for _, mr := range mrs {
		mrKey := fmt.Sprintf("%d:%d", mr.ProjectID, mr.IID)

		// Get all notes for this MR
		notesOpts := &gitlab.ListMergeRequestNotesOptions{
			Sort:    gitlab.Ptr("asc"),
			OrderBy: gitlab.Ptr("created_at"),
			ListOptions: gitlab.ListOptions{
				PerPage: 100,
			},
		}

		notes, _, err := git.Notes.ListMergeRequestNotes(mr.ProjectID, mr.IID, notesOpts)
		if err != nil {
			fmt.Printf("⚠️  Error fetching notes for MR !%d in project %d: %v\n", mr.IID, mr.ProjectID, err)
			continue
		}

		// Find new notes since last check
		lastSeenID := state.LastSeenNoteID[mrKey]
		newComments := []string{}

		for _, note := range notes {
			// Skip if we've already seen this note
			if note.ID <= lastSeenID {
				continue
			}

			// Skip system notes (like "assigned to", "merged", etc.)
			if note.System {
				continue
			}

			// Skip our own comments
			if note.Author.ID == currentUser.ID {
				// Still update the last seen ID
				if note.ID > state.LastSeenNoteID[mrKey] {
					state.LastSeenNoteID[mrKey] = note.ID
				}
				continue
			}

			// New comment from someone else!
			newComments = append(newComments, fmt.Sprintf("@%s", note.Author.Username))

			// Update last seen ID
			if note.ID > state.LastSeenNoteID[mrKey] {
				state.LastSeenNoteID[mrKey] = note.ID
			}
		}

		// Send notification if there are new comments
		if len(newComments) > 0 {
			projectPath := mr.References.Full[:len(mr.References.Full)-len(fmt.Sprintf("!%d", mr.IID))-1]

			var msg string
			if len(newComments) == 1 {
				msg = fmt.Sprintf("%s commented on %s !%d '%s'", newComments[0], projectPath, mr.IID, mr.Title)
			} else {
				msg = fmt.Sprintf("%d new comments on %s !%d '%s'", len(newComments), projectPath, mr.IID, mr.Title)
			}

			fmt.Println("💬 " + msg)

			err := beeep.Notify("GitLab Comment", msg, "")
			if err != nil {
				fmt.Printf("⚠️  Error sending notification: %v\n", err)
			}
		}
	}
}

func loadState() *State {
	state := &State{
		KnownApprovals: make(map[string]bool),
		LastSeenNoteID: make(map[string]int64),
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
