package commands

import (
	"context"
	"fmt"
	"time"

	"github.com/jh125486/pdf2qti/internal/itembank"
)

// CreateQuizCmd creates ONE unpublished Canvas New Quiz whose groups draw random
// questions from several existing Item Banks, in the order given.
type CreateQuizCmd struct {
	CourseID         string        `help:"Canvas course ID."                                                                                                                          required:""`
	Title            string        `help:"Title of the new quiz."                                                                                                                     required:""`
	Draw             []string      `help:"Draw N random questions from an existing Item Bank, as \"Exact bank name=N\" (split at the last =). Repeat for each bank, in quiz order."   required:""                                                                                                     sep:"none"`
	BaseURL          string        `default:"https://unt.instructure.com"                                                                                                             help:"Canvas base URL."`
	Username         string        `env:"CANVAS_USERNAME"                                                                                                                             help:"Canvas login username, used to log in headless Chrome if the persisted session has expired."`
	Password         string        `env:"CANVAS_PASSWORD"                                                                                                                             help:"Canvas login password, used to log in headless Chrome if the persisted session has expired."`
	ChromeProfileDir string        `env:"PDF2QTI_CHROME_PROFILE_DIR"                                                                                                                  help:"Persisted headless Chrome profile directory (default: a pdf2qti directory under the OS user-config dir)."`
	BrowserURL       string        `help:"Attach to an existing Chrome remote-debugging session instead of launching headless Chrome (manual escape hatch)."`
	Timeout          time.Duration `help:"Limit the whole run (0 = automatic budget). On expiry the quiz may exist with only some of its groups: check it in Canvas before retrying."`
	DryRun           bool          `help:"Validate the request and report the action without browser changes."`

	creator itembank.MultiQuizCreator
}

// Run validates the request, then drives the quiz builder. The quiz is never
// published and nothing is ever deleted: a failure part-way reports which banks
// were added and where the quiz is.
func (c *CreateQuizCmd) Run(ctx context.Context, _ *CLI) error {
	req := &itembank.MultiQuizRequest{
		BaseURL: c.BaseURL, BrowserURL: c.BrowserURL, Username: c.Username, Password: c.Password,
		CourseID: c.CourseID, Title: c.Title, Timeout: c.Timeout,
	}
	for _, spec := range c.Draw {
		draw, err := itembank.ParseQuizDraw(spec)
		if err != nil {
			return fmt.Errorf("--draw: %w", err)
		}
		req.Draws = append(req.Draws, draw)
	}
	if err := req.Validate(); err != nil {
		return err
	}
	logger := loggerFrom(ctx)
	if c.DryRun {
		for _, d := range req.Draws {
			logger.Info("would add a random group", "bank", d.BankName, "questions", d.Count)
		}
		logger.Info("would create quiz", "course", c.CourseID, "title", req.Title, "banks", len(req.Draws))
		return nil
	}
	profileDir, err := prepareChromeProfile(c.BrowserURL, c.ChromeProfileDir)
	if err != nil {
		return err
	}
	req.ChromeProfileDir = profileDir
	creator := c.creator
	if creator == nil {
		creator = itembank.ChromedpImporter{}
	}
	quiz, err := creator.CreateQuiz(ctx, req)
	if err != nil {
		return fmt.Errorf("create quiz %q: %w", req.Title, err)
	}
	logger.Info("created quiz", "course", c.CourseID, "quiz", quiz.Title, "quiz_url", quiz.QuizURL, "banks", len(quiz.Draws), "questions", quiz.QuestionCount)
	return nil
}
