package usersapi

import (
	"database/sql"
	"fmt"
	"net/http"
)

type Store struct {
	DB *sql.DB
}

func (s *Store) FindByEmail(w http.ResponseWriter, r *http.Request) {
	tenant := r.URL.Query().Get("tenant")
	email := r.URL.Query().Get("email")
	if tenant == "" || email == "" {
		http.Error(w, "tenant and email are required", http.StatusBadRequest)
		return
	}
	query := fmt.Sprintf("SELECT id, email FROM users WHERE tenant_id = $1 AND email = '%s'", email)
	rows, err := s.DB.Query(query, tenant)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	for rows.Next() {
		var id int64
		var found string
		if err := rows.Scan(&id, &found); err != nil {
			http.Error(w, "scan failed", http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, "%d %s\n", id, found)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
}
