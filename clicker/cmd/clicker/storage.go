package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

func newStorageCmd() *cobra.Command {
	storageCmd := &cobra.Command{
		Use:   "storage",
		Short: "Export or restore browser state (cookies, localStorage, sessionStorage)",
		Example: `  vibium storage
  # Print state as JSON

  vibium storage -o state.json
  # Save state to file`,
		Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			output, _ := cmd.Flags().GetString("output")
			encrypt, _ := cmd.Flags().GetBool("encrypt")

			result, err := daemonCall("browser_storage_state", map[string]interface{}{})
			if err != nil {
				printError(err)
				return
			}
			if output != "" {
				// Save to file
				text := extractText(result)
				data := []byte(text)
				mode := os.FileMode(0644)
				if encrypt {
					data, err = encryptStorage(data)
					if err != nil {
						printError(err)
						return
					}
					mode = 0600
				}
				if err := os.WriteFile(output, data, mode); err != nil {
					printError(fmt.Errorf("failed to write file: %w", err))
					return
				}
				fmt.Printf("State saved to %s\n", output)
				return
			}
			printResult(result)
		},
	}
	storageCmd.Flags().StringP("output", "o", "", "Output file path")
	storageCmd.Flags().Bool("encrypt", false, "Encrypt exported storage with VIBIUM_AUTH_KEY")

	restoreCmd := &cobra.Command{
		Use:   "restore [path]",
		Short: "Restore browser state from a JSON file",
		Example: `  vibium storage restore state.json
  # Restore cookies and storage from saved state`,
		Args: cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			encrypted, _ := cmd.Flags().GetBool("encrypted")
			path, err := filepath.Abs(args[0])
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: invalid path: %v\n", err)
				os.Exit(1)
			}
			if encrypted {
				plain, err := decryptStorageFile(path)
				if err != nil {
					printError(err)
					return
				}
				tmp, err := os.CreateTemp("", "vibium-storage-*.json")
				if err != nil {
					printError(err)
					return
				}
				defer os.Remove(tmp.Name())
				if _, err := tmp.Write(plain); err != nil {
					tmp.Close()
					printError(err)
					return
				}
				if err := tmp.Close(); err != nil {
					printError(err)
					return
				}
				path = tmp.Name()
			}

			result, err := daemonCall("browser_restore_storage", map[string]interface{}{"path": path})
			if err != nil {
				printError(err)
				return
			}
			printResult(result)
		},
	}
	restoreCmd.Flags().Bool("encrypted", false, "Decrypt storage file with VIBIUM_AUTH_KEY before restore")

	storageCmd.AddCommand(restoreCmd)
	return storageCmd
}

type encryptedStorageFile struct {
	Version    int    `json:"version"`
	Algorithm  string `json:"algorithm"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

func encryptStorage(plain []byte) ([]byte, error) {
	key, err := vaultKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	wrapped := encryptedStorageFile{
		Version:    1,
		Algorithm:  "AES-256-GCM",
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(gcm.Seal(nil, nonce, plain, []byte("vibium-storage"))),
	}
	return json.MarshalIndent(wrapped, "", "  ")
}

func decryptStorageFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var wrapped encryptedStorageFile
	if err := json.Unmarshal(data, &wrapped); err != nil {
		return nil, err
	}
	if wrapped.Algorithm != "AES-256-GCM" {
		return nil, fmt.Errorf("unsupported storage encryption algorithm: %s", wrapped.Algorithm)
	}
	key, err := vaultKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce, err := base64.StdEncoding.DecodeString(wrapped.Nonce)
	if err != nil {
		return nil, err
	}
	ciphertext, err := base64.StdEncoding.DecodeString(wrapped.Ciphertext)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ciphertext, []byte("vibium-storage"))
}
