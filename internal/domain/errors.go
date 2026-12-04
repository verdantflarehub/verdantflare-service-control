package domain

import "fmt"

type Error struct {
	Status  int
	Code    string
	Message string
	Details any `json:"details,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

func NewError(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// Preserve the typed cause without exposing connection details in the string.
type CatalogTaskFailure struct {
	Err    error
	TaskID string
	Stage  CatalogUpdateStage
}

func (e *CatalogTaskFailure) Error() string {
	return fmt.Sprintf("更新任务 %s（%s）未完成，请回读原任务", e.TaskID, e.Stage)
}
func (e *CatalogTaskFailure) Unwrap() error { return e.Err }
