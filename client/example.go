package client

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
)

// ExampleUsage demonstrates the complete usage flow of the Octo client.
//
// This example creates, modifies, and deletes data. Replace the placeholders
// using a disposable test workspace. For a read-only start, see README.md.
func ExampleUsage() {
	apiClient := NewClient(
		"https://octo.example.com",
		WithAPIKey("replace-with-test-workspace-api-key"),
		WithTimeout(3*time.Minute),
	)

	// 1. Create a knowledge base
	fmt.Println("1. Creating knowledge base...")
	kb := &KnowledgeBase{
		Name:        "Test Knowledge Base",
		Description: "This is a test knowledge base",
		ChunkingConfig: ChunkingConfig{
			ChunkSize:    500,
			ChunkOverlap: 50,
			Separators:   []string{"\n\n", "\n", ". ", "? ", "! "},
		},
		ImageProcessingConfig: ImageProcessingConfig{
			ModelID: "image_model_id",
		},
		EmbeddingModelID: "embedding_model_id",
		SummaryModelID:   "summary_model_id",
	}

	createdKB, err := apiClient.CreateKnowledgeBase(context.Background(), kb)
	if err != nil {
		fmt.Printf("Failed to create knowledge base: %v\n", err)
		return
	}
	if createdKB == nil || createdKB.ID == "" {
		fmt.Println("Missing knowledge base ID; stopping example")
		return
	}
	fmt.Printf("Knowledge base created successfully: ID=%s, Name=%s\n", createdKB.ID, createdKB.Name)

	// 2. Upload knowledge file
	fmt.Println("\n2. Uploading knowledge file...")
	filePath := "path/to/sample.pdf"
	var knowledgeID string

	// Check if file exists before uploading
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		fmt.Printf("File does not exist: %s, skipping upload step\n", filePath)
	} else {
		// Add metadata
		metadata := map[string]string{
			"source": "local",
			"type":   "document",
		}
		knowledge, err := apiClient.CreateKnowledgeFromFile(context.Background(), createdKB.ID, filePath, metadata, nil, "", "", nil)
		if err != nil {
			fmt.Printf("Failed to upload knowledge file: %v\n", err)
		} else {
			knowledgeID = knowledge.ID
			fmt.Printf("File uploaded successfully: Knowledge ID=%s, Title=%s\n", knowledge.ID, knowledge.Title)
		}
	}

	// For Markdown input without a file, see CreateManualKnowledge.

	// 3. Create a model
	fmt.Println("\n3. Creating model...")
	modelRequest := &CreateModelRequest{
		Name:        "Test Model",
		Type:        ModelTypeKnowledgeQA,
		Source:      ModelSourceLocal,
		Description: "This is a test model",
		Parameters: ModelParameters{
			"temperature": 0.7,
			"top_p":       0.9,
		},
		IsDefault: false,
	}

	model, err := apiClient.CreateModel(context.Background(), modelRequest)
	if err != nil {
		fmt.Printf("Failed to create model: %v\n", err)
	} else {
		fmt.Printf("Model created successfully: ID=%s, Name=%s\n", model.ID, model.Name)
	}

	// List all models
	models, err := apiClient.ListModels(context.Background())
	if err != nil {
		fmt.Printf("Failed to get model list: %v\n", err)
	} else {
		fmt.Printf("System has %d models\n", len(models))
	}

	// 4. Create a session
	fmt.Println("\n4. Creating session...")
	sessionRequest := &CreateSessionRequest{
		Title:       "Test Session",
		Description: "A test session for knowledge Q&A",
	}

	session, err := apiClient.CreateSession(context.Background(), sessionRequest)
	if err != nil {
		fmt.Printf("Failed to create session: %v\n", err)
		return
	}
	if session == nil || session.ID == "" {
		fmt.Println("Missing session ID; stopping example")
		return
	}
	fmt.Printf("Session created successfully: ID=%s\n", session.ID)

	// 5. Perform knowledge Q&A (using streaming API)
	fmt.Println("\n5. Performing knowledge Q&A...")
	question := "What is artificial intelligence?"
	fmt.Printf("Question: %s\nAnswer: ", question)

	// Collect answer fragments when the caller needs the full answer.
	var answer strings.Builder
	var references []*SearchResult

	err = apiClient.KnowledgeQAStream(context.Background(),
		session.ID,
		&KnowledgeQARequest{Query: question, KnowledgeBaseIDs: []string{createdKB.ID}},
		func(response *StreamResponse) error {
			if response.ResponseType == ResponseTypeAnswer {
				answer.WriteString(response.Content)
			}

			if response.Done && len(response.KnowledgeReferences) > 0 {
				references = response.KnowledgeReferences
			}
			return nil
		})

	if err != nil {
		fmt.Printf("Q&A failed: %v\n", err)
	} else {
		fmt.Printf("%s\n", answer.String())
		if len(references) > 0 {
			fmt.Println("References:")
			for i, ref := range references {
				if ref != nil {
					fmt.Printf("%d. %.50s\n", i+1, ref.Content)
				}
			}
		}
	}

	// 6. Perform another streaming Q&A
	fmt.Println("\n6. Performing streaming Q&A...")
	streamQuestion := "What is machine learning?"
	fmt.Printf("Question: %s\nAnswer: ", streamQuestion)

	err = apiClient.KnowledgeQAStream(context.Background(),
		session.ID,
		&KnowledgeQARequest{Query: streamQuestion, KnowledgeBaseIDs: []string{createdKB.ID}},
		func(response *StreamResponse) error {
			fmt.Print(response.Content)
			return nil
		},
	)
	if err != nil {
		fmt.Printf("\nStreaming Q&A failed: %v\n", err)
	}
	fmt.Println() // Line break

	// 7. Get session messages
	fmt.Println("\n7. Getting session messages...")
	messages, err := apiClient.GetRecentMessages(context.Background(), session.ID, 10)
	if err != nil {
		fmt.Printf("Failed to get session messages: %v\n", err)
	} else {
		fmt.Printf("Retrieved %d recent messages:\n", len(messages))
		for i, msg := range messages {
			fmt.Printf("%d. Role: %s, Content: %.30s\n", i+1, msg.Role, msg.Content)
		}
	}

	// 8. Edit only a chunk from the document uploaded by this example.
	// Newly uploaded documents may still be waiting for parsing.
	if knowledgeID != "" {
		fmt.Println("\n8. Managing knowledge chunks...")
		chunks, total, err := apiClient.ListKnowledgeChunks(context.Background(), knowledgeID, 1, 10)
		if err != nil {
			fmt.Printf("Failed to get knowledge chunks: %v\n", err)
		} else {
			fmt.Printf("Knowledge has %d chunks, retrieved %d chunks\n", total, len(chunks))

			if len(chunks) > 0 {
				// Update the first chunk
				chunkID := chunks[0].ID
				updateRequest := &UpdateChunkRequest{
					ExpectedRevision: &chunks[0].ContentRevision,
					Content:          "Updated chunk content - " + chunks[0].Content,
					IsEnabled:        chunks[0].IsEnabled,
				}

				updatedChunk, err := apiClient.UpdateChunk(context.Background(), knowledgeID, chunkID, updateRequest)
				if err != nil {
					fmt.Printf("Failed to update chunk: %v\n", err)
				} else {
					fmt.Printf("Chunk updated successfully: ID=%s\n", updatedChunk.ID)
				}
			}
		}
	}

	// 9. Clean up resources (optional, in actual use, keep or delete as needed)
	fmt.Println("\n9. Cleaning up resources...")
	if err := apiClient.DeleteSession(context.Background(), session.ID); err != nil {
		fmt.Printf("Failed to delete session: %v\n", err)
	} else {
		fmt.Println("Session deleted")
	}

	// Remove only the document created here.
	if knowledgeID != "" {
		if err := apiClient.DeleteKnowledge(context.Background(), knowledgeID); err != nil {
			fmt.Printf("Failed to delete knowledge: %v\n", err)
		} else {
			fmt.Println("Knowledge deleted")
		}
	}

	if err := apiClient.DeleteKnowledgeBase(context.Background(), createdKB.ID); err != nil {
		fmt.Printf("Failed to delete knowledge base: %v\n", err)
	} else {
		fmt.Println("Knowledge base deleted")
	}

	fmt.Println("\nExample completed")
}
