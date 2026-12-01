package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	examenespb "Prueba-Go/gen/examenes"
)

// calificacionMinimaPorDefecto es el porcentaje que se exige a un examen que no
// declara el suyo. Es el 80% que estuvo fijo en el código hasta ahora, así que
// los exámenes existentes se comportan exactamente igual.
const calificacionMinimaPorDefecto = 80.0

// minimaEfectiva devuelve la mínima a aplicar a partir de lo guardado.
//
// Un valor fuera de (0, 100] se trata como "sin configurar" y NO como "todo el
// mundo aprueba": si por un fallo de migración o un registro viejo la mínima
// llegara como 0, aprobar a todos en silencio convertiría el examen en una
// formalidad, y de ahí sale la constancia DC-3.
func minimaEfectiva(v float64) float64 {
	if v <= 0 || v > 100 {
		return calificacionMinimaPorDefecto
	}
	return v
}

// minimaParaGuardar normaliza lo que manda el instructor al editar. 0 significa
// "no cambiar", que es distinto de "usa la de por defecto".
func minimaParaGuardar(v float64) float64 {
	if v <= 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// evaluaIntento calcula el porcentaje y si aprueba.
//
// El margen de 1e-9 existe porque el porcentaje sale de una división en coma
// flotante: 4 de 5 puede resultar 79.99999999999999 y reprobar a quien sacó
// exactamente la mínima.
func evaluaIntento(puntaje, puntajeMax, minima float64) (porcentaje float64, aprobado bool) {
	if puntajeMax <= 0 {
		// Un examen sin puntos no se puede aprobar ni reprobar con sentido.
		return 0, false
	}
	porcentaje = puntaje / puntajeMax * 100
	return porcentaje, porcentaje+1e-9 >= minima
}

// CalificacionMinima devuelve la mínima para aprobar un examen.
func (r *postgresExamenesRepository) CalificacionMinima(ctx context.Context, examenID string) (float64, error) {
	var m sql.NullFloat64
	err := r.db.QueryRowContext(ctx,
		`SELECT calificacion_minima::float8 FROM examenes WHERE id = $1::uuid`, examenID).Scan(&m)
	if err != nil {
		return 0, err
	}
	if !m.Valid {
		return calificacionMinimaPorDefecto, nil
	}
	return minimaEfectiva(m.Float64), nil
}

// respuestaGuardada es lo que se archiva de cada respuesta de un intento.
type respuestaGuardada struct {
	PreguntaID     string `json:"pregunta_id"`
	OpcionID       string `json:"opcion_id"`
	RespuestaTexto string `json:"respuesta_texto"`
}

// registrarIntento añade una fila al historial y devuelve el número de intento.
//
// `respuestas_examen` solo guarda la última respuesta a cada pregunta
// (UNIQUE(user_id, pregunta_id) con ON CONFLICT DO UPDATE), así que sin esta
// tabla un alumno que reprueba tres veces y aprueba a la cuarta deja un solo
// intento visible, y el instructor no puede saber cuántos hubo ni cómo evolucionó.
func (r *postgresExamenesRepository) registrarIntento(
	ctx context.Context,
	examenID, userID, userName string,
	puntaje, puntajeMax, porcentaje, minima float64,
	aprobado bool,
	respuestas []*examenespb.RespuestaInput,
) (int32, error) {
	archivo := make([]respuestaGuardada, 0, len(respuestas))
	for _, x := range respuestas {
		archivo = append(archivo, respuestaGuardada{
			PreguntaID: x.PreguntaId, OpcionID: x.OpcionId, RespuestaTexto: x.RespuestaTexto,
		})
	}
	crudo, err := json.Marshal(archivo)
	if err != nil {
		return 0, err
	}

	var numero int32
	err = r.db.QueryRowContext(ctx,
		`INSERT INTO intentos_examen
		        (examen_id, user_id, user_name, numero, puntaje, puntaje_max, porcentaje, minima, aprobado, respuestas)
		 VALUES ($1::uuid, $2::uuid, $3::text,
		         (SELECT COALESCE(MAX(numero), 0) + 1 FROM intentos_examen
		           WHERE examen_id = $1::uuid AND user_id = $2::uuid),
		         $4::float8, $5::float8, $6::float8, $7::float8, $8::boolean, $9::jsonb)
		 RETURNING numero`,
		examenID, userID, userName, puntaje, puntajeMax, porcentaje, minima, aprobado, string(crudo),
	).Scan(&numero)
	return numero, err
}

// GetIntentos devuelve el historial de un alumno en un examen, del primero al último.
func (r *postgresExamenesRepository) GetIntentos(ctx context.Context, examenID, userID string) ([]*examenespb.Intento, error) {
	type fila struct {
		Numero     int32     `db:"numero"`
		Puntaje    float64   `db:"puntaje"`
		PuntajeMax float64   `db:"puntaje_max"`
		Porcentaje float64   `db:"porcentaje"`
		Minima     float64   `db:"minima"`
		Aprobado   bool      `db:"aprobado"`
		CreatedAt  time.Time `db:"created_at"`
	}
	var filas []*fila
	if err := r.db.SelectContext(ctx, &filas,
		`SELECT numero, puntaje::float8 AS puntaje, puntaje_max::float8 AS puntaje_max,
		        porcentaje::float8 AS porcentaje, minima::float8 AS minima, aprobado, created_at
		   FROM intentos_examen
		  WHERE examen_id = $1::uuid AND user_id = $2::uuid
		  ORDER BY numero`, examenID, userID); err != nil {
		return nil, err
	}
	out := make([]*examenespb.Intento, 0, len(filas))
	for _, f := range filas {
		out = append(out, &examenespb.Intento{
			Numero: f.Numero, Puntaje: f.Puntaje, PuntajeMax: f.PuntajeMax,
			Porcentaje: f.Porcentaje, CalificacionMinima: f.Minima, Aprobado: f.Aprobado,
			CreatedAt: f.CreatedAt.Format(time.RFC3339),
		})
	}
	return out, nil
}

// EstadoExamenesCurso dice qué exámenes de un curso le faltan por aprobar a un
// alumno. Es lo que el gateway consulta antes de emitir la constancia DC-3.
//
// Solo cuentan los exámenes con al menos una pregunta: uno vacío no se puede
// aprobar y bloquearía la constancia para siempre. El porcentaje se calcula
// contra TODAS las preguntas del examen, no solo las contestadas, de modo que
// dejar preguntas en blanco no sube la nota.
func (r *postgresExamenesRepository) EstadoExamenesCurso(ctx context.Context, capacitacionID, userID string) (*examenespb.EstadoExamenesResponse, error) {
	type fila struct {
		ID       string  `db:"id"`
		Titulo   string  `db:"titulo"`
		Minima   float64 `db:"minima"`
		Maximo   float64 `db:"maximo"`
		Obtenido float64 `db:"obtenido"`
		Intentos int32   `db:"intentos"`
	}
	var filas []*fila
	if err := r.db.SelectContext(ctx, &filas,
		`SELECT ex.id::text AS id, ex.title AS titulo,
		        COALESCE(ex.calificacion_minima, 80)::float8 AS minima,
		        COALESCE((SELECT SUM(COALESCE(p.valor, 1)) FROM preguntas p
		                   WHERE p.examen_id = ex.id), 0)::float8 AS maximo,
		        COALESCE((SELECT SUM(COALESCE(p.valor, 1))
		                    FROM respuestas_examen re
		                    JOIN preguntas p ON p.id = re.pregunta_id
		                    JOIN opciones  o ON o.id = re.opcion_id AND o.es_correcta
		                   WHERE re.examen_id = ex.id AND re.user_id = $2::uuid), 0)::float8 AS obtenido,
		        (SELECT COUNT(*) FROM intentos_examen i
		          WHERE i.examen_id = ex.id AND i.user_id = $2::uuid)::int AS intentos
		   FROM examenes ex
		  WHERE ex.capacitacion_id = $1::uuid
		    AND ex.deleted_at IS NULL
		    AND EXISTS (SELECT 1 FROM preguntas p WHERE p.examen_id = ex.id)
		  ORDER BY ex.created_at`, capacitacionID, userID); err != nil {
		return nil, err
	}

	resp := &examenespb.EstadoExamenesResponse{Total: int32(len(filas))}
	for _, f := range filas {
		minima := minimaEfectiva(f.Minima)
		porcentaje, aprobado := evaluaIntento(f.Obtenido, f.Maximo, minima)
		if aprobado {
			continue
		}
		resp.Pendientes = append(resp.Pendientes, &examenespb.ExamenPendiente{
			ExamenId: f.ID, Titulo: f.Titulo, CalificacionMinima: minima,
			Porcentaje: porcentaje, Intentos: f.Intentos,
		})
	}
	return resp, nil
}
