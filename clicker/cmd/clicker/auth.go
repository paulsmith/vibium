package main

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

type vaultFile map[string]vaultEntry

type vaultEntry struct {
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

type vaultCredential struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func newAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Manage encrypted login credentials",
	}

	saveCmd := &cobra.Command{
		Use:   "save [name]",
		Short: "Save credentials in the encrypted local auth vault",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			username, _ := cmd.Flags().GetString("username")
			password, _ := cmd.Flags().GetString("password")
			passwordStdin, _ := cmd.Flags().GetBool("password-stdin")
			if username == "" {
				printError(fmt.Errorf("--username is required"))
				return
			}
			if passwordStdin {
				line, err := bufio.NewReader(os.Stdin).ReadString('\n')
				if err != nil && err != io.EOF {
					printError(err)
					return
				}
				password = strings.TrimRight(line, "\r\n")
			}
			if password == "" {
				printError(fmt.Errorf("--password or --password-stdin is required"))
				return
			}
			if err := vaultSave(args[0], vaultCredential{Username: username, Password: password}); err != nil {
				printError(err)
				return
			}
			fmt.Printf("Saved auth entry: %s\n", args[0])
		},
	}
	saveCmd.Flags().String("username", "", "Username to save")
	saveCmd.Flags().String("password", "", "Password to save")
	saveCmd.Flags().Bool("password-stdin", false, "Read password from stdin")

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List saved auth entry names",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			vault, err := readVault()
			if err != nil {
				printError(err)
				return
			}
			names := make([]string, 0, len(vault))
			for name := range vault {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				fmt.Println(name)
			}
		},
	}

	removeCmd := &cobra.Command{
		Use:   "remove [name]",
		Short: "Remove a saved auth entry",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			vault, err := readVault()
			if err != nil {
				printError(err)
				return
			}
			delete(vault, args[0])
			if err := writeVault(vault); err != nil {
				printError(err)
				return
			}
			fmt.Printf("Removed auth entry: %s\n", args[0])
		},
	}

	loginCmd := &cobra.Command{
		Use:   "login [name]",
		Short: "Fill login fields from the encrypted auth vault",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			userSelector, _ := cmd.Flags().GetString("username-selector")
			passwordSelector, _ := cmd.Flags().GetString("password-selector")
			submitSelector, _ := cmd.Flags().GetString("submit-selector")
			if userSelector == "" || passwordSelector == "" {
				printError(fmt.Errorf("--username-selector and --password-selector are required"))
				return
			}
			cred, err := vaultLoad(args[0])
			if err != nil {
				printError(err)
				return
			}
			if _, err := daemonCall("browser_fill", map[string]interface{}{"selector": userSelector, "value": cred.Username}); err != nil {
				printError(err)
				return
			}
			if _, err := daemonCall("browser_fill", map[string]interface{}{"selector": passwordSelector, "value": cred.Password}); err != nil {
				printError(err)
				return
			}
			if submitSelector != "" {
				if _, err := daemonCall("browser_click", map[string]interface{}{"selector": submitSelector}); err != nil {
					printError(err)
					return
				}
			}
			fmt.Printf("Filled auth entry: %s\n", args[0])
		},
	}
	loginCmd.Flags().String("username-selector", "", "Selector for the username field")
	loginCmd.Flags().String("password-selector", "", "Selector for the password field")
	loginCmd.Flags().String("submit-selector", "", "Optional selector to click after filling credentials")

	cmd.AddCommand(saveCmd)
	cmd.AddCommand(listCmd)
	cmd.AddCommand(removeCmd)
	cmd.AddCommand(loginCmd)
	return cmd
}

func vaultSave(name string, cred vaultCredential) error {
	vault, err := readVault()
	if err != nil {
		return err
	}
	key, err := vaultKey()
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	plain, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	vault[name] = vaultEntry{
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(gcm.Seal(nil, nonce, plain, []byte(name))),
	}
	return writeVault(vault)
}

func vaultLoad(name string) (vaultCredential, error) {
	vault, err := readVault()
	if err != nil {
		return vaultCredential{}, err
	}
	entry, ok := vault[name]
	if !ok {
		return vaultCredential{}, fmt.Errorf("auth entry not found: %s", name)
	}
	key, err := vaultKey()
	if err != nil {
		return vaultCredential{}, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return vaultCredential{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return vaultCredential{}, err
	}
	nonce, err := base64.StdEncoding.DecodeString(entry.Nonce)
	if err != nil {
		return vaultCredential{}, err
	}
	ciphertext, err := base64.StdEncoding.DecodeString(entry.Ciphertext)
	if err != nil {
		return vaultCredential{}, err
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, []byte(name))
	if err != nil {
		return vaultCredential{}, fmt.Errorf("decrypt auth entry: %w", err)
	}
	var cred vaultCredential
	if err := json.Unmarshal(plain, &cred); err != nil {
		return vaultCredential{}, err
	}
	return cred, nil
}

func vaultKey() ([]byte, error) {
	secret := os.Getenv("VIBIUM_AUTH_KEY")
	if secret == "" {
		return nil, fmt.Errorf("VIBIUM_AUTH_KEY is required for auth vault encryption")
	}
	sum := sha256.Sum256([]byte(secret))
	return sum[:], nil
}

func readVault() (vaultFile, error) {
	path, err := vaultPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return vaultFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	var vault vaultFile
	if err := json.Unmarshal(data, &vault); err != nil {
		return nil, err
	}
	if vault == nil {
		vault = vaultFile{}
	}
	return vault, nil
}

func writeVault(vault vaultFile) error {
	path, err := vaultPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(vault, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func vaultPath() (string, error) {
	if path := os.Getenv("VIBIUM_AUTH_VAULT"); path != "" {
		return path, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "vibium", "auth-vault.json"), nil
}
