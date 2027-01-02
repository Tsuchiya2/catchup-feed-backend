package source

import (
	"encoding/json"
	"errors"
	"net/http"

	"catchup-feed/internal/handler/http/respond"
	srcUC "catchup-feed/internal/usecase/source"
)

type CreateHandler struct{ Svc srcUC.Service }

// ServeHTTP ソース作成
// @Summary      ソース作成
// @Description  新しいソースを作成します
// @Tags         sources
// @Security     BearerAuth
// @Accept       json
// @Produce      json
// @Param        source body CreateRequest true "ソース情報"
// @Success      201 "Created"
// @Failure      400 {object} respond.ErrorResponse "Bad request - invalid input"
// @Failure      401 {object} respond.ErrorResponse "Authentication required - missing or invalid JWT token"
// @Failure      409 {object} respond.ErrorResponse "Conflict - feed URL already registered"
// @Failure      500 {object} respond.ErrorResponse "サーバーエラー"
// @Router       /sources [post]
func (h CreateHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req CreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respond.SafeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Name == "" || req.FeedURL == "" || req.Category == "" {
		respond.SafeError(w, http.StatusBadRequest,
			errors.New("name, feedURL and category required"))
		return
	}
	err := h.Svc.Create(r.Context(), srcUC.CreateInput{
		Name: req.Name, FeedURL: req.FeedURL,
		Category: req.Category, Lang: req.Lang, Kind: req.Kind,
	})
	if err != nil {
		respondSaveError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}
