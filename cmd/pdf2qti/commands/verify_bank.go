package commands

import (
	"context"
	"fmt"
	"time"

	"github.com/jh125486/pdf2qti/internal/itembank"
)

// VerifyBankCmd compares a live Canvas New Quizzes Item Bank with the QTI
// package it was imported from. It reads Canvas through the browser and changes
// nothing; it fails, listing every difference, when the bank does not match.
type VerifyBankCmd struct {
	CourseID         string        `help:"Canvas course ID."                                                                                                 required:""`
	BankName         string        `help:"Exact Item Bank name."                                                                                             required:""`
	Package          string        `help:"QTI ZIP package the bank was imported from."                                                                       required:""                                                                                                     type:"path"`
	BaseURL          string        `default:"https://unt.instructure.com"                                                                                    help:"Canvas base URL."`
	Username         string        `env:"CANVAS_USERNAME"                                                                                                    help:"Canvas login username, used to log in headless Chrome if the persisted session has expired."`
	Password         string        `env:"CANVAS_PASSWORD"                                                                                                    help:"Canvas login password, used to log in headless Chrome if the persisted session has expired."`
	ChromeProfileDir string        `env:"PDF2QTI_CHROME_PROFILE_DIR"                                                                                         help:"Persisted headless Chrome profile directory (default: a pdf2qti directory under the OS user-config dir)."`
	BrowserURL       string        `help:"Attach to an existing Chrome remote-debugging session instead of launching headless Chrome (manual escape hatch)."`
	OnExisting       string        `default:"fail"                                                                                                           enum:"fail,append"                                                                                              help:"How the bank was imported: with append, questions in the bank beyond the package are not differences."`
	Timeout          time.Duration `help:"Limit the whole run (0 = automatic budget)."`

	verifier itembank.Verifier
}

// Run validates the flags and package, reads the live bank and fails with the
// full list of differences when it does not match the package.
func (c *VerifyBankCmd) Run(ctx context.Context, _ *CLI) error {
	if err := itembank.ValidateTimeout(c.Timeout); err != nil {
		return fmt.Errorf("--timeout: %w", err)
	}
	budget := newRunBudget(c.Timeout) // reading the package counts too
	bankName, err := itembank.NormalizeBankName(c.BankName)
	if err != nil {
		return fmt.Errorf("--bank-name: %w", err)
	}
	if err := validateQTIPackage(c.Package); err != nil {
		return err
	}
	packageInfo, err := inspectQTIPackage(c.Package)
	if err != nil {
		return err
	}
	profileDir, err := prepareChromeProfile(c.BrowserURL, c.ChromeProfileDir)
	if err != nil {
		return err
	}
	verifier := c.verifier
	if verifier == nil {
		verifier = itembank.ChromedpImporter{}
	}
	timeout, err := budget.remaining("the verification", noChangeAdvice)
	if err != nil {
		return err
	}
	result, err := verifier.VerifyBank(ctx, &itembank.VerifyRequest{
		BaseURL: c.BaseURL, BrowserURL: c.BrowserURL, ChromeProfileDir: profileDir,
		Username: c.Username, Password: c.Password, CourseID: c.CourseID,
		BankName: bankName, Package: c.Package, Append: c.OnExisting == "append", ExpectedQuestions: packageInfo.ItemCount, Timeout: timeout,
	})
	if err != nil {
		return budget.report(err)
	}
	if err := result.Err(); err != nil {
		return err
	}
	for _, w := range result.Warnings {
		loggerFrom(ctx).Warn("not fully verified", "bank", bankName, "detail", w)
	}
	loggerFrom(ctx).Info("verified Item Bank against the package", "bank", bankName, "bank_url", result.BankURL, "questions", result.LiveQuestions)
	return nil
}
