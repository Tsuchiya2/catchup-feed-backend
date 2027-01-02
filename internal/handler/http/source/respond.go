package source

import (
	"errors"
	"net/http"
	"net/url"

	"catchup-feed/internal/domain/entity"
	"catchup-feed/internal/handler/http/respond"
	srcUC "catchup-feed/internal/usecase/source"
)

// respondSaveError maps the errors of Service.Create / Service.Update to
// HTTP statuses (D-55 (2)): not-found → 404, feed URL collision → 409,
// validation → 400, anything else (DB failure, timeout) → sanitized 500.
func respondSaveError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	var vErr *entity.ValidationError
	// entity.ValidateURL は構文エラーを ValidationError ではなく url.Parse の
	// *url.Error のまま包んで返すため、入力エラーとして別に拾う。
	var urlErr *url.Error
	switch {
	case errors.Is(err, srcUC.ErrSourceNotFound):
		code = http.StatusNotFound
	case errors.Is(err, srcUC.ErrDuplicateSource):
		code = http.StatusConflict
	case errors.As(err, &vErr), errors.As(err, &urlErr):
		code = http.StatusBadRequest
	}
	respond.SafeError(w, code, err)
}
