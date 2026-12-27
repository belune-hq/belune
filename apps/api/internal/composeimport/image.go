package composeimport

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/distribution/reference"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/belune-hq/belune/internal/dbengine"
)

// proxyImages are reverse proxies Belune replaces. caddy is one only when it takes
// the web ports.
var proxyImages = map[string]bool{
	"library/traefik": true, "traefik/traefik": true, "jc21/nginx-proxy-manager": true,
	"nginxproxy/nginx-proxy": true, "jwilder/nginx-proxy": true, "linuxserver/swag": true,
}

// imageRef splits an image reference; ok is false when it is not one.
func imageRef(image string) (ref reference.Named, ok bool) {
	ref, err := reference.ParseNormalizedNamed(image)
	return ref, err == nil
}

func isProxy(svc types.ServiceConfig) bool {
	ref, ok := imageRef(svc.Image)
	if !ok {
		return false
	}
	repo := reference.Path(ref)
	if proxyImages[repo] {
		return true
	}
	if repo != "library/caddy" {
		return false
	}
	return slices.ContainsFunc(svc.Ports, func(p types.ServicePortConfig) bool {
		return p.Published == "80" || p.Published == "443"
	})
}

func (pl *planner) image(name string, st *state) {
	svc := st.svc
	var unset []string
	for _, raw := range pl.rawValues(name, "image") {
		unset = append(unset, pl.unset(raw)...)
		break // the service's own value wins over what it extends
	}
	switch {
	case len(unset) > 0:
		pl.refuse(name, "image", "the image name uses %s, which is not set in your .env", strings.Join(unset, ", "))
		return
	case svc.Image == "":
		pl.refuse(name, "image", "0.4.0 cannot build; create an app from the repo instead, or leave this service out")
		return
	}
	if _, ok := imageRef(svc.Image); !ok {
		pl.refuse(name, "image", "%q is not a valid image reference", svc.Image)
		return
	}
	st.app.Image = svc.Image
	if svc.Build != nil {
		pl.warn(name, "build", "`build` is ignored: the image %s is used as published", svc.Image)
		return
	}
	pl.mapped(name, "image", "runs the image %s", svc.Image)
}

// notManaged are images people use as a database that have no managed equivalent.
var notManaged = []string{"pgvector", "postgis", "timescaledb", "mariadb", "valkey", "percona", "bitnami"}

// engineDataDirs is where each engine keeps its data.
var engineDataDirs = map[string]string{
	"postgres": "/var/lib/postgresql", "mysql": "/var/lib/mysql",
	"redis": "/data", "mongo": "/data/db",
}

func (pl *planner) databaseOffer(name string, st *state) {
	ref, ok := imageRef(st.svc.Image)
	if !ok {
		return
	}
	engine := strings.TrimPrefix(reference.Path(ref), "library/")
	_, managed := dbengine.DefaultVersions[engine]
	if reference.Domain(ref) != "docker.io" || reference.Path(ref) != "library/"+engine || !managed {
		for _, n := range notManaged {
			if strings.Contains(reference.Path(ref), n) {
				pl.warn(name, "database", "no managed database offer: %s is not one of the official postgres, mysql, redis or mongo images", st.svc.Image)
				break
			}
		}
		return
	}

	env := pl.envValues(name, st)
	offer := &DatabaseOffer{Engine: engine, NetworkAlias: st.app.NetworkAlias, ReferencedBy: []string{}, Reasons: []string{}}
	tagged, hasTag := ref.(reference.Tagged)
	if hasTag && tagged.Tag() != "latest" {
		offer.Version = tagged.Tag()
	} else {
		offer.Version = dbengine.DefaultVersions[engine]
		pl.choice(name, "database_version",
			fmt.Sprintf("the file names no %s version; a managed database needs one", engine),
			PlanOption{ID: offer.Version, Label: engine + " " + offer.Version, Default: true}).When = whenDatabase
	}
	if _, digest := ref.(reference.Digested); digest {
		pl.warn(name, "image_digest", "a managed database follows the tag, not the pinned digest").When = whenDatabase
	}

	off := func(format string, args ...any) { offer.Reasons = append(offer.Reasons, fmt.Sprintf(format, args...)) }
	carried := pl.credentials(engine, env, offer, off)
	pl.databaseBlockers(name, st, engine, off)
	offer.DefaultOn = len(offer.Reasons) == 0
	st.offer = offer
	st.managed = offer.DefaultOn
	if a := pl.answer(name, "database"); a != "" {
		st.managed = a == KindDatabase
	}
	if a := pl.answer(name, "database_version"); a != "" {
		offer.Version = a
	}
	if pl.resolving() && st.managed {
		// A managed database can be none of these, whatever was answered.
		deny := func(format string, args ...any) {
			pl.refuse(name, "database.unsupported", format, args...).When = whenDatabase
		}
		switch {
		case st.job:
			deny("another service waits for it to finish, so it cannot be a managed database")
		case st.parent != "" || len(st.children) > 0:
			deny("it shares a network namespace, so it cannot be a managed database")
		case engine == "mysql" && strings.EqualFold(offer.Credentials.User, "root"):
			deny("MYSQL_USER is root, which a managed mysql does not allow")
		}
	}
	offer.ReferencedBy = pl.referencedBy(name)

	message := "run it as a managed " + engine + " database (it starts empty)"
	if !offer.DefaultOn {
		message += "; off by default because " + strings.Join(offer.Reasons, "; ")
	}
	pl.choice(name, "database", message,
		PlanOption{ID: KindDatabase, Label: "Managed database", Default: offer.DefaultOn},
		PlanOption{ID: KindApplication, Label: "Plain container", Default: !offer.DefaultOn})

	var dropped []string
	for _, key := range slices.Sorted(maps.Keys(env)) {
		if !carried[key] {
			dropped = append(dropped, key)
		}
	}
	if len(dropped) > 0 {
		pl.warn(name, "database_env", "a managed database does not take %s", strings.Join(dropped, ", ")).When = whenDatabase
	}
	if len(st.svc.Ports) > 0 {
		pl.warn(name, "database_ports", "a managed database does not publish ports; reach it from your machine through an SSH tunnel").When = whenDatabase
	}
}

// credentials copies what the image would have configured itself with, and turns
// the offer off where a managed database could not be signed in to the same way.
func (pl *planner) credentials(engine string, env map[string]string, offer *DatabaseOffer, off func(string, ...any)) map[string]bool {
	carried := map[string]bool{}
	take := func(key string) string {
		carried[key] = true
		return env[key]
	}
	c := &offer.Credentials
	switch engine {
	case "postgres":
		c.User, c.Password, c.DatabaseName = take("POSTGRES_USER"), take("POSTGRES_PASSWORD"), take("POSTGRES_DB")
		// The image's own defaults, which differ from a managed database's.
		c.User = orDefault(c.User, "postgres")
		c.DatabaseName = orDefault(c.DatabaseName, c.User)
		if env["POSTGRES_HOST_AUTH_METHOD"] == "trust" {
			off("it accepts connections without a password")
		} else if c.Password == "" {
			off("the file sets no POSTGRES_PASSWORD")
		}
	case "mysql":
		c.User, c.Password = take("MYSQL_USER"), take("MYSQL_PASSWORD")
		c.DatabaseName, c.RootPassword = take("MYSQL_DATABASE"), take("MYSQL_ROOT_PASSWORD")
		switch {
		case strings.EqualFold(c.User, "root"):
			off("MYSQL_USER is root, which is not allowed")
		case c.User != "" && c.Password == "":
			off("MYSQL_USER has no MYSQL_PASSWORD")
		case c.User == "" && c.RootPassword == "":
			off("the file sets no password")
		}
	case "mongo":
		c.User, c.Password = take("MONGO_INITDB_ROOT_USERNAME"), take("MONGO_INITDB_ROOT_PASSWORD")
		if c.User == "" || c.Password == "" {
			off("the file sets no root username and password, and a managed mongo requires them")
		}
	case "redis":
		// The official image takes no password from the environment, and one set on
		// the command line turns the offer off anyway.
		off("a managed redis requires a password, and clients of this one send none")
	}
	return carried
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// databaseBlockers lists what a service does that a managed database cannot.
func (pl *planner) databaseBlockers(name string, st *state, engine string, off func(string, ...any)) {
	svc := st.svc
	if svc.Command != nil || svc.Entrypoint != nil {
		off("it sets its own command")
	}
	if len(svc.Secrets) > 0 || len(svc.Configs) > 0 {
		off("it mounts secrets or configs")
	}
	for _, key := range slices.Sorted(maps.Keys(svc.Environment)) {
		if strings.HasSuffix(key, "_FILE") {
			off("%s reads a value from a file", key)
		}
	}
	dataDir := engineDataDirs[engine]
	for _, v := range svc.Volumes {
		switch {
		case strings.HasPrefix(v.Target, "/docker-entrypoint-initdb.d"):
			off("it runs initialisation scripts")
		case v.Type == types.VolumeTypeBind && looksLikeFile(v.Source) && !isTimezone(v):
			off("it mounts the config file %s", path.Base(v.Source))
		case v.Type == types.VolumeTypeVolume && v.Source != "" && (v.Target == dataDir || strings.HasPrefix(v.Target, dataDir+"/")):
			if decl, ok := pl.p.Volumes[v.Source]; ok && pl.facts.ExistingVolumes[decl.Name].Exists {
				off("the data volume %s already exists and a managed database starts empty", decl.Name)
			}
		}
	}
	if st.job {
		off("another service waits for it to finish, so it is a job")
	}
	if st.parent != "" || len(st.children) > 0 {
		off("it shares a network namespace with another service")
	}
	if replicas(svc) != 1 {
		off("it asks for %d replicas", replicas(svc))
	}
}

// referencedBy lists the variables of other services that mention name as a word.
// maxReferencedBy bounds a list that every database offer would otherwise repeat.
const maxReferencedBy = 100

// referencedBy lists the `environment` values that mention a service. The index is
// built once: looking each name up separately is quadratic.
func (pl *planner) referencedBy(name string) []string {
	if pl.envIndex == nil {
		wanted := map[string]bool{}
		for _, other := range pl.names {
			wanted[strings.ToLower(other)] = true
		}
		idx := referenceIndex{wanted: wanted, found: map[string]*references{}, limit: maxReferencedBy}
		for _, other := range pl.names {
			env := pl.p.Services[other].Environment
			for _, key := range slices.Sorted(maps.Keys(env)) {
				if v := env[key]; v != nil {
					idx.scan(other, "."+key, *v)
				}
			}
		}
		pl.envIndex = idx.found
	}
	if r := pl.envIndex[strings.ToLower(name)]; r != nil {
		return slices.Clone(r.shown)
	}
	return []string{}
}
