package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/naming"
	"github.com/belune-hq/belune/internal/pkg/crypto"
	"github.com/belune-hq/belune/internal/status"
	"github.com/belune-hq/belune/internal/store/generated"
)

// mysql has no entry: unlike the others, root isn't a safe default user (see
// CreateRecord) — its default is derived from the slug instead.
var defaultDatabaseUsers = map[string]string{
	"postgres": "postgres",
	"redis":    "default",
	"mongo":    "admin",
}

// DatabaseRecordParams describes a managed database to create. An empty
// credential takes the engine's default, or a random password.
type DatabaseRecordParams struct {
	Name, Slug, Type, Version string

	User, Password, DatabaseName, RootPassword string

	// "other" type only.
	Image                                     string
	ContainerPort                             int32
	DataDir                                   string
	Env                                       map[string]string
	BackupMode, BackupCommand, RestoreCommand string
}

// SetKeyring lets the service store credentials.
func (s *DatabaseService) SetKeyring(k *crypto.Keyring) { s.keyring = k }

// CreateRecord builds the credentials and inserts the database row with its final
// slug. It queues nothing: enqueue NewProvisionDBTask AFTER the caller's
// transaction commits. The caller has validated the request and applied the type's
// defaults. ⚠️ q must be a transaction.
func (s *DatabaseService) CreateRecord(ctx context.Context, q *generated.Queries, project generated.Project, req DatabaseRecordParams) (generated.Database, map[string]string, error) {
	isOther := req.Type == "other"

	baseSlug := naming.Slugify(req.Name)
	if req.Slug != "" {
		baseSlug = naming.Slugify(req.Slug)
	}

	// Build credentials. For known engines these are well-known keys consumed by
	// the per-engine env in provisioning; for "other" the map is passed verbatim
	// as container env (so it doubles as the env/credentials the image needs).
	creds := make(map[string]string)
	if isOther {
		for k, v := range req.Env {
			creds[k] = v
		}
	} else {
		// Generate random password
		passwordBytes := make([]byte, 16)
		if _, err := rand.Read(passwordBytes); err != nil {
			return generated.Database{}, nil, fmt.Errorf("generate credentials: %w", err)
		}
		password := hex.EncodeToString(passwordBytes)

		// Determine effective credential values
		user := defaultDatabaseUsers[req.Type]
		dbName := req.Name
		if req.Type == "mysql" {
			// root isn't a real app-scoped user, and Belune's own backup/restore/
			// health-check tooling authenticates as root via root_password (see
			// backup_db_task.go) — the app gets a real, scoped user instead,
			// named after the slug (a clean identifier, unlike the display name).
			user = baseSlug
			dbName = baseSlug
		}
		if req.User != "" {
			user = req.User
		}
		if req.Password != "" {
			password = req.Password
		}
		if req.DatabaseName != "" {
			dbName = req.DatabaseName
		}

		switch req.Type {
		case "postgres":
			creds["user"] = user
			creds["password"] = password
			creds["database"] = dbName
		case "mysql":
			rootPassword := ""
			if req.RootPassword != "" {
				rootPassword = req.RootPassword
			} else {
				rootPasswordBytes := make([]byte, 16)
				if _, err := rand.Read(rootPasswordBytes); err != nil {
					return generated.Database{}, nil, fmt.Errorf("generate root password: %w", err)
				}
				rootPassword = hex.EncodeToString(rootPasswordBytes)
			}
			creds["root_password"] = rootPassword
			creds["user"] = user
			creds["password"] = password
			creds["database"] = dbName
		case "redis":
			creds["password"] = password
		case "mongo":
			creds["username"] = user
			creds["password"] = password
		}
	}

	credsJSON, err := json.Marshal(creds)
	if err != nil {
		return generated.Database{}, nil, fmt.Errorf("marshal credentials: %w", err)
	}

	encrypted, err := s.keyring.Encrypt(credsJSON)
	if err != nil {
		return generated.Database{}, nil, fmt.Errorf("encrypt credentials: %w", err)
	}

	// "other"-type provisioning columns (NULL/none for known engines).
	imageCol := pgtype.Text{}
	portCol := pgtype.Int4{}
	dataDirCol := pgtype.Text{}
	backupCmdCol := pgtype.Text{}
	restoreCmdCol := pgtype.Text{}
	backupMode := "none"
	if isOther {
		imageCol = pgtype.Text{String: req.Image, Valid: true}
		portCol = pgtype.Int4{Int32: req.ContainerPort, Valid: true}
		dataDirCol = pgtype.Text{String: req.DataDir, Valid: true}
		backupMode = req.BackupMode
		if req.BackupMode == "command" {
			backupCmdCol = pgtype.Text{String: req.BackupCommand, Valid: true}
			restoreCmdCol = pgtype.Text{String: req.RestoreCommand, Valid: true}
		}
	}

	db, err := q.CreateDatabase(ctx, generated.CreateDatabaseParams{
		ProjectID:            project.ID,
		Type:                 req.Type,
		Name:                 req.Name,
		Slug:                 baseSlug,
		Version:              req.Version,
		Status:               status.DatabaseCreating,
		InternalHost:         pgtype.Text{},
		InternalPort:         pgtype.Int4{},
		CredentialsEncrypted: encrypted,
		Image:                imageCol,
		ContainerPort:        portCol,
		DataDir:              dataDirCol,
		BackupMode:           backupMode,
		BackupCommand:        backupCmdCol,
		RestoreCommand:       restoreCmdCol,
	})
	if err != nil {
		return generated.Database{}, nil, err
	}
	// Construct final slug: {projectSlug}-{baseSlug}-{shortId}
	dbIDStr := fmt.Sprintf("%x-%x-%x-%x-%x",
		db.ID.Bytes[0:4], db.ID.Bytes[4:6], db.ID.Bytes[6:8], db.ID.Bytes[8:10], db.ID.Bytes[10:16])
	finalSlug := fmt.Sprintf("%s-%s-%s", project.Slug, baseSlug, dbIDStr[:8])
	if err := q.UpdateDatabaseSlug(ctx, generated.UpdateDatabaseSlugParams{
		ID:   db.ID,
		Slug: finalSlug,
	}); err != nil {
		return generated.Database{}, nil, err
	}
	db.Slug = finalSlug
	return db, creds, nil
}

// NewProvisionDBTask is the job that creates a new database's container.
func NewProvisionDBTask(databaseID pgtype.UUID) (*asynq.Task, error) {
	payload, err := json.Marshal(map[string]string{"database_id": uuidToString(databaseID)})
	if err != nil {
		return nil, fmt.Errorf("marshal provision payload: %w", err)
	}
	return asynq.NewTask("provision_db", payload), nil
}
