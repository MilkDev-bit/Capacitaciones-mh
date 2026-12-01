package repository

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"

	examenespb "Prueba-Go/gen/examenes"

	"github.com/jmoiron/sqlx"
	"google.golang.org/grpc/metadata"
)

type Examen struct {
	ID             string    `db:"id"`
	Title          string    `db:"title"`
	Description    string    `db:"description"`
	InstructorID   *string   `db:"instructor_id"`
	CapacitacionID *string   `db:"capacitacion_id"`
	CreatedAt      time.Time `db:"created_at"`
	YaRespondido   bool      `db:"ya_respondido"`
	Porcentaje     float64   `db:"porcentaje"`
}

type Pregunta struct {
	ID       string  `db:"id"`
	ExamenID string  `db:"examen_id"`
	Texto    string  `db:"texto"`
	Tipo     string  `db:"tipo"`
	Valor    float64 `db:"valor"`
	Orden    int32   `db:"orden"`
}

type Opcion struct {
	ID         string `db:"id"`
	PreguntaID string `db:"pregunta_id"`
	Texto      string `db:"texto"`
	EsCorrecta bool   `db:"es_correcta"`
}

type ResultadoRow struct {
	UserID     string  `db:"user_id"`
	UserName   string  `db:"user_name"`
	Puntaje    float64 `db:"puntaje"`
	Porcentaje float64 `db:"porcentaje"`
}

// ExamenesRepository contrato.
type ExamenesRepository interface {
	// Edición conservando las respuestas ya registradas.
	EditarRepository

	List(ctx context.Context) ([]*Examen, error)
	// cursosRevisables son capacitaciones que el instructor puede revisar sin
	// haberlas creado. Las calcula cursos-service y llegan por el gateway.
	ListByInstructor(ctx context.Context, instructorID string, cursosRevisables []string) ([]*Examen, error)
	ListByUser(ctx context.Context, userID string) ([]*Examen, error)
	FindByID(ctx context.Context, examenID string) (*Examen, error)
	FindByIDWithUser(ctx context.Context, examenID, userID string) (*Examen, error)
	GetPreguntas(ctx context.Context, examenID string) ([]*Pregunta, error)
	GetOpciones(ctx context.Context, preguntaID string) ([]*Opcion, error)
	Create(ctx context.Context, req *examenespb.CreateExamenRequest) (*Examen, error)
	Delete(ctx context.Context, examenID string) error
	SubmitRespuestas(ctx context.Context, examenID, userID string, respuestas []*examenespb.RespuestaInput) (*examenespb.ResultadoResponse, error)
	GetResultados(ctx context.Context, examenID string) ([]*ResultadoRow, error)
	GetRespuestasUsuario(ctx context.Context, examenID, userID string) (*examenespb.RespuestasResponse, error)
	// CalificacionMinima es el porcentaje que hay que sacar para aprobar.
	CalificacionMinima(ctx context.Context, examenID string) (float64, error)
	// GetIntentos es el historial de envíos de un alumno en un examen.
	GetIntentos(ctx context.Context, examenID, userID string) ([]*examenespb.Intento, error)
	// EstadoExamenesCurso lista los exámenes de un curso que el alumno no ha aprobado.
	EstadoExamenesCurso(ctx context.Context, capacitacionID, userID string) (*examenespb.EstadoExamenesResponse, error)
	// PuedeVerExamen autoriza la lectura de resultados: dueño del examen, o
	// revisor del curso al que está enlazado.
	PuedeVerExamen(ctx context.Context, examenID, userID string, cursosRevisables []string) (bool, error)
}

type postgresExamenesRepository struct{ db *sqlx.DB }

func NewExamenesRepository(db *sqlx.DB) ExamenesRepository {
	return &postgresExamenesRepository{db: db}
}

// metaVal extrae un valor del gRPC incoming metadata.
func metaVal(ctx context.Context, key string) string {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get(key); len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

func (r *postgresExamenesRepository) List(ctx context.Context) ([]*Examen, error) {
	var e []*Examen
	return e, r.db.SelectContext(ctx, &e,
		`SELECT id, title, COALESCE(description,'') description, instructor_id,
		        capacitacion_id, created_at FROM examenes WHERE deleted_at IS NULL ORDER BY created_at DESC`)
}

func (r *postgresExamenesRepository) ListByInstructor(ctx context.Context, instructorID string, cursosRevisables []string) ([]*Examen, error) {
	const columnas = `SELECT id, title, COALESCE(description,'') description, instructor_id,
	                         capacitacion_id, created_at FROM examenes`

	// Sin cursos asignados, la consulta es la de siempre.
	if len(cursosRevisables) == 0 {
		var e []*Examen
		return e, r.db.SelectContext(ctx, &e,
			columnas+` WHERE deleted_at IS NULL AND instructor_id=$1 ORDER BY created_at DESC`,
			instructorID)
	}

	// Con asignaciones se suman los exámenes ENLAZADOS a esos cursos, aunque los
	// haya creado otra persona: es justo lo que el administrador quiso al
	// asignar el curso para revisión. Los exámenes sueltos de otros instructores
	// —sin capacitación, o de cursos que no le tocan— siguen sin aparecer.
	consulta, args, err := sqlx.In(
		columnas+` WHERE deleted_at IS NULL
		             AND (instructor_id = ? OR capacitacion_id IN (?))
		           ORDER BY created_at DESC`, instructorID, cursosRevisables)
	if err != nil {
		return nil, err
	}
	var e []*Examen
	return e, r.db.SelectContext(ctx, &e, r.db.Rebind(consulta), args...)
}

// PuedeVerExamen decide si un instructor puede leer los resultados de un examen.
//
// Existe porque InstructorGetResultados no comprobaba NADA: bastaba con probar
// identificadores de examen para leer las calificaciones de los alumnos de
// cualquier otro instructor. El middleware solo valida el rol.
//
// Con userID vacío devuelve true, para no romper las llamadas internas que no
// tienen un instructor detrás.
func (r *postgresExamenesRepository) PuedeVerExamen(ctx context.Context, examenID, userID string, cursosRevisables []string) (bool, error) {
	if userID == "" {
		return true, nil
	}

	var dueno sql.NullString
	var capID sql.NullString
	err := r.db.QueryRowxContext(ctx,
		`SELECT instructor_id::text, capacitacion_id::text FROM examenes
		  WHERE id = $1::uuid AND deleted_at IS NULL`, examenID).Scan(&dueno, &capID)
	if err != nil {
		return false, err
	}
	return autorizaExamen(dueno.String, capID.String, userID, cursosRevisables), nil
}

// autorizaExamen es la decisión en sí, separada de la consulta para poder
// probarla.
//
// Dos vías y ninguna más: ser el dueño del examen, o poder revisar el curso al
// que está enlazado. Un examen SIN curso (capacitacionID vacío) solo lo ve su
// dueño: no hay nada que lo ate a una asignación.
func autorizaExamen(duenoID, capacitacionID, userID string, cursosRevisables []string) bool {
	if userID == "" {
		// Llamada interna, sin instructor detrás.
		return true
	}
	// El `duenoID != ""` es redundante hoy —con userID vacío ya se devolvió
	// arriba, y una cadena vacía nunca iguala a un id real— pero se deja escrito:
	// si alguien quita el retorno temprano de arriba, esto es lo único que
	// impediría que un examen con instructor_id nulo quedara abierto.
	if duenoID != "" && duenoID == userID {
		return true
	}
	if capacitacionID == "" {
		return false
	}
	for _, c := range cursosRevisables {
		if c == capacitacionID {
			return true
		}
	}
	return false
}

func (r *postgresExamenesRepository) ListByUser(ctx context.Context, userID string) ([]*Examen, error) {
	var e []*Examen
	return e, r.db.SelectContext(ctx, &e,
		`SELECT ex.id, ex.title, COALESCE(ex.description,'') description, ex.instructor_id,
		        ex.capacitacion_id, ex.created_at,
		        EXISTS(
		           SELECT 1 FROM respuestas_examen r WHERE r.examen_id=ex.id AND r.user_id=$1
		        ) AS ya_respondido,
		        COALESCE((
		           SELECT CASE WHEN SUM(COALESCE(p2.valor,1))>0
		                       THEN SUM(CASE WHEN o2.es_correcta THEN COALESCE(p2.valor,1) ELSE 0 END)/SUM(COALESCE(p2.valor,1))*100
		                       ELSE 0 END
		           FROM respuestas_examen r2
		           INNER JOIN preguntas p2 ON p2.id=r2.pregunta_id
		           LEFT  JOIN opciones  o2 ON o2.id=r2.opcion_id
		           WHERE r2.examen_id=ex.id AND r2.user_id=$1
		        ),0) AS porcentaje
		   FROM examenes ex
		   LEFT JOIN asignaciones_examen a ON a.examen_id=ex.id AND a.user_id=$1
		  WHERE ex.deleted_at IS NULL
		    AND (a.user_id=$1 OR ex.capacitacion_id IS NOT NULL OR true)
		  ORDER BY ex.created_at DESC`, userID)
}

func (r *postgresExamenesRepository) FindByID(ctx context.Context, examenID string) (*Examen, error) {
	e := &Examen{}
	return e, r.db.GetContext(ctx, e,
		`SELECT id, title, COALESCE(description,'') description, instructor_id,
		        capacitacion_id, created_at, false AS ya_respondido, 0 AS porcentaje FROM examenes WHERE id=$1 AND deleted_at IS NULL`, examenID)
}

// FindByIDWithUser trae el examen y, si userID no está vacío, si ese usuario ya
// lo respondió y con qué porcentaje.
//
// userID vacío es válido: el gateway lo usa para leer la estructura del examen
// al revisar resultados, donde no hay "usuario actual". Antes se comparaba
// `user_id = ''` contra una columna UUID, Postgres respondía "invalid input
// syntax for type uuid" y como el gateway descartaba ese error, el detalle de
// respuestas salía vacío ("Sin respuesta" en todo) y el puntaje máximo caía al
// valor por defecto de 10. NULLIF convierte '' en NULL, que no iguala a nada.
func (r *postgresExamenesRepository) FindByIDWithUser(ctx context.Context, examenID, userID string) (*Examen, error) {
	e := &Examen{}
	return e, r.db.GetContext(ctx, e,
		`SELECT ex.id, ex.title, COALESCE(ex.description,'') description, ex.instructor_id,
		        ex.capacitacion_id, ex.created_at,
		        EXISTS(
		           SELECT 1 FROM respuestas_examen r WHERE r.examen_id=ex.id AND r.user_id=NULLIF($2::text,'')::uuid
		        ) AS ya_respondido,
		        COALESCE((
		           SELECT CASE WHEN SUM(COALESCE(p2.valor,1))>0
		                       THEN SUM(CASE WHEN o2.es_correcta THEN COALESCE(p2.valor,1) ELSE 0 END)/SUM(COALESCE(p2.valor,1))*100
		                       ELSE 0 END
		           FROM respuestas_examen r2
		           INNER JOIN preguntas p2 ON p2.id=r2.pregunta_id
		           LEFT  JOIN opciones  o2 ON o2.id=r2.opcion_id
		           WHERE r2.examen_id=ex.id AND r2.user_id=NULLIF($2::text,'')::uuid
		        ),0) AS porcentaje
		 FROM examenes ex WHERE ex.id=$1 AND ex.deleted_at IS NULL`, examenID, userID)
}

func (r *postgresExamenesRepository) GetPreguntas(ctx context.Context, examenID string) ([]*Pregunta, error) {
	var pqs []*Pregunta
	return pqs, r.db.SelectContext(ctx, &pqs,
		`SELECT id, examen_id, texto, tipo, valor, orden FROM preguntas
		  WHERE examen_id=$1 ORDER BY orden`, examenID)
}

func (r *postgresExamenesRepository) GetOpciones(ctx context.Context, preguntaID string) ([]*Opcion, error) {
	var opts []*Opcion
	return opts, r.db.SelectContext(ctx, &opts,
		`SELECT id, pregunta_id, texto, es_correcta FROM opciones WHERE pregunta_id=$1`, preguntaID)
}

func (r *postgresExamenesRepository) Create(ctx context.Context, req *examenespb.CreateExamenRequest) (*Examen, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var instructorID *string
	if req.UserId != "" {
		instructorID = &req.UserId
	}
	var capID *string
	if req.CapacitacionId != "" {
		capID = &req.CapacitacionId
	}

	var examenID string
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO examenes(title,description,instructor_id,capacitacion_id,calificacion_minima)
		 VALUES($1,$2,$3,$4,$5::numeric) RETURNING id`,
		req.Title, req.Description, instructorID, capID, minimaEfectiva(req.CalificacionMinima),
	).Scan(&examenID); err != nil {
		return nil, err
	}

	for _, p := range req.Preguntas {
		tipo := p.Tipo
		if tipo == "" {
			tipo = "multiple_choice"
		}
		var preguntaID string
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO preguntas(examen_id,texto,tipo,valor,orden) VALUES($1,$2,$3,$4,$5) RETURNING id`,
			examenID, p.Texto, tipo, p.Valor, p.Orden,
		).Scan(&preguntaID); err != nil {
			return nil, err
		}
		for _, o := range p.Opciones {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO opciones(pregunta_id,texto,es_correcta) VALUES($1,$2,$3)`,
				preguntaID, o.Texto, o.EsCorrecta); err != nil {
				return nil, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return r.FindByID(ctx, examenID)
}

func (r *postgresExamenesRepository) Delete(ctx context.Context, examenID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE examenes SET deleted_at=NOW() WHERE id=$1`, examenID)
	return err
}

func (r *postgresExamenesRepository) SubmitRespuestas(ctx context.Context, examenID, userID string, respuestas []*examenespb.RespuestaInput) (*examenespb.ResultadoResponse, error) {
	userName := metaVal(ctx, "x-user-name")
	if userName == "" {
		userName = "Estudiante"
	}

	// La mínima es del examen, no una constante: la fija el instructor al crearlo
	// o editarlo (80% si no dice nada).
	minima, err := r.CalificacionMinima(ctx, examenID)
	if err != nil {
		return nil, err
	}

	// Verificar si el usuario ya aprobó este examen con la mínima vigente.
	//
	// Se compara contra la mínima de AHORA: si el instructor la sube después de
	// que alguien aprobó, esa persona puede volver a presentarlo.
	var prevPuntaje float64
	var prevTotal float64
	_ = r.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(CASE WHEN o.es_correcta THEN COALESCE(p.valor, 1) ELSE 0 END), 0),
		       COALESCE(SUM(COALESCE(p.valor, 1)), 0)
		  FROM respuestas_examen re
		  JOIN preguntas p ON p.id = re.pregunta_id
		  LEFT JOIN opciones o ON o.id = re.opcion_id
		 WHERE re.examen_id = $1 AND re.user_id = $2
	`, examenID, userID).Scan(&prevPuntaje, &prevTotal)
	if prevTotal > 0 {
		if _, yaAprobo := evaluaIntento(prevPuntaje, prevTotal, minima); yaAprobo {
			return nil, fmt.Errorf("Ya respondiste este examen con una calificación aprobatoria (>= %.0f%%)", minima)
		}
	}

	// Obtener preguntas del examen para calcular puntaje.
	preguntas, err := r.GetPreguntas(ctx, examenID)
	if err != nil {
		return nil, err
	}

	// Map preguntaID → pregunta.
	pqMap := make(map[string]*Pregunta, len(preguntas))
	var puntajeMax float64
	for _, p := range preguntas {
		pqMap[p.ID] = p
		puntajeMax += p.Valor
	}

	var puntaje float64
	for _, resp := range respuestas {
		pq, ok := pqMap[resp.PreguntaId]
		if !ok {
			continue
		}
		if pq.Tipo != "open_text" && resp.OpcionId != "" {
			var esCorrecta bool
			r.db.QueryRowContext(ctx,
				`SELECT es_correcta FROM opciones WHERE id=$1 AND pregunta_id=$2`,
				resp.OpcionId, resp.PreguntaId,
			).Scan(&esCorrecta)
			if esCorrecta {
				puntaje += pq.Valor
			}
		}

		var optID interface{} = nil
		if resp.OpcionId != "" {
			optID = resp.OpcionId
		}

		// Guardar respuesta con user_name denormalizado.
		_, err := r.db.ExecContext(ctx,
			`INSERT INTO respuestas_examen(examen_id,user_id,user_name,pregunta_id,opcion_id,respuesta_texto,respondido_at)
			 VALUES($1,$2,$3,$4,$5,$6,NOW()) ON CONFLICT(user_id,pregunta_id) DO UPDATE
			 SET opcion_id=EXCLUDED.opcion_id, respuesta_texto=EXCLUDED.respuesta_texto,
			     user_name=EXCLUDED.user_name, respondido_at=NOW()`,
			examenID, userID, userName, resp.PreguntaId, optID, resp.RespuestaTexto)
		if err != nil {
			log.Printf("[ERROR] SubmitRespuestas insert error user=%s pregunta=%s: %v", userID, resp.PreguntaId, err)
		}
	}

	// Registrar en asignaciones_examen para que ListByUser funcione.
	r.db.ExecContext(ctx,
		`INSERT INTO asignaciones_examen(examen_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`,
		examenID, userID)

	porcentaje, aprobado := evaluaIntento(puntaje, puntajeMax, minima)

	// Cada envío queda en el historial. Si el registro falla no se pierde el
	// resultado del alumno —sus respuestas ya están guardadas—, pero se avisa.
	intento, err := r.registrarIntento(ctx, examenID, userID, userName,
		puntaje, puntajeMax, porcentaje, minima, aprobado, respuestas)
	if err != nil {
		log.Printf("[ERROR] SubmitRespuestas: no se pudo registrar el intento examen=%s user=%s: %v",
			examenID, userID, err)
	}

	examen, _ := r.FindByID(ctx, examenID)
	return &examenespb.ResultadoResponse{
		ExamenId: examenID, Titulo: examen.Title,
		Puntaje: puntaje, PuntajeMax: puntajeMax, Porcentaje: porcentaje,
		Aprobado: aprobado, CalificacionMinima: minima, Intento: intento,
	}, nil
}

func (r *postgresExamenesRepository) GetResultados(ctx context.Context, examenID string) ([]*ResultadoRow, error) {
	var rows []*ResultadoRow
	return rows, r.db.SelectContext(ctx, &rows,
		`SELECT re.user_id,
		        COALESCE(NULLIF(re.user_name,''),'Estudiante') user_name,
		        COALESCE(SUM(CASE WHEN o.es_correcta THEN COALESCE(p.valor,1) ELSE 0 END),0) puntaje,
		        CASE WHEN SUM(COALESCE(p.valor,1))>0
		             THEN SUM(CASE WHEN o.es_correcta THEN COALESCE(p.valor,1) ELSE 0 END)/SUM(COALESCE(p.valor,1))*100
		             ELSE 0 END porcentaje
		   FROM respuestas_examen re
		   LEFT JOIN preguntas p ON p.id = re.pregunta_id
		   LEFT JOIN opciones o ON o.id = re.opcion_id
		  WHERE re.examen_id = $1
		  GROUP BY re.user_id, re.user_name ORDER BY porcentaje DESC`, examenID)
}

func (r *postgresExamenesRepository) GetRespuestasUsuario(ctx context.Context, examenID, userID string) (*examenespb.RespuestasResponse, error) {
	type row struct {
		PreguntaID     string  `db:"pregunta_id"`
		PreguntaTexto  string  `db:"pregunta_texto"`
		OpcionID       string  `db:"opcion_id"`
		RespuestaTexto string  `db:"respuesta_texto"`
		EsCorrecta     bool    `db:"es_correcta"`
		Valor          float64 `db:"valor"`
	}
	var rows []*row
	if err := r.db.SelectContext(ctx, &rows,
		`SELECT re.pregunta_id, p.texto pregunta_texto,
		        COALESCE(re.opcion_id::text,'') opcion_id,
		        COALESCE(re.respuesta_texto,'') respuesta_texto,
		        COALESCE(o.es_correcta, false) es_correcta,
		        p.valor
		   FROM respuestas_examen re
		   JOIN preguntas p ON p.id = re.pregunta_id
		   LEFT JOIN opciones o ON o.id = re.opcion_id
		  WHERE re.examen_id=$1 AND re.user_id=$2`, examenID, userID); err != nil {
		return nil, err
	}
	var puntaje float64
	var puntajeMax float64
	details := make([]*examenespb.RespuestaDetalle, 0, len(rows))
	for _, rw := range rows {
		puntajeMax += rw.Valor
		if rw.EsCorrecta {
			puntaje += rw.Valor
		}
		details = append(details, &examenespb.RespuestaDetalle{
			PreguntaId: rw.PreguntaID, PreguntaTexto: rw.PreguntaTexto,
			OpcionId: rw.OpcionID, RespuestaTexto: rw.RespuestaTexto,
			EsCorrecta: rw.EsCorrecta,
		})
	}
	porcentaje := 0.0
	if puntajeMax > 0 {
		porcentaje = puntaje / puntajeMax * 100
	}
	return &examenespb.RespuestasResponse{
		Respuestas: details, Puntaje: puntaje, Porcentaje: porcentaje,
	}, nil
}
