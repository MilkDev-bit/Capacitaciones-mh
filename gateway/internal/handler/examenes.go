package handler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"Prueba-Go/gateway/internal/clients"
	"Prueba-Go/gateway/internal/middleware"
	cursospb "Prueba-Go/gen/cursos"
	examenespb "Prueba-Go/gen/examenes"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/metadata"
)

func examenesASCII(s string) string {
	r := strings.NewReplacer(
		"á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ñ", "n", "ü", "u",
		"Á", "A", "É", "E", "Í", "I", "Ó", "O", "Ú", "U", "Ñ", "N", "Ü", "U",
	).Replace(s)
	var b strings.Builder
	for _, c := range r {
		if c >= 0x20 && c <= 0x7E {
			b.WriteRune(c)
		}
	}
	return b.String()
}

type ExamenesHandler struct {
	c *clients.Clients
	// dc3 se avisa cuando alguien aprueba un examen: es la segunda mitad de la
	// condición para emitir la constancia (la primera es terminar las lecciones).
	dc3 *DC3Handler
}

func NewExamenesHandler(c *clients.Clients, dc3 *DC3Handler) *ExamenesHandler {
	return &ExamenesHandler{c: c, dc3: dc3}
}

// validarMinima acepta 0 (no indicada) o un porcentaje de 1 a 100.
func validarMinima(v float64) bool { return v == 0 || (v >= 1 && v <= 100) }

// alAprobar dispara la emisión de la constancia cuando el alumno acaba de
// aprobar un examen.
//
// Con la constancia condicionada a los exámenes, quien termina las lecciones
// antes de aprobar no vuelve a completar nada: sin este aviso la constancia no
// saldría hasta que alguien la pidiera a mano. Corre en segundo plano y no puede
// hacer fallar la entrega del examen.
func (h *ExamenesHandler) alAprobar(examenID, userID string) {
	if h.dc3 == nil {
		return
	}
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ex, err := h.c.Examenes.GetExamen(bg, &examenespb.ExamenUserRequest{ExamenId: examenID, UserId: userID})
		if err != nil || ex.GetCapacitacionId() == "" {
			return
		}
		h.dc3.EmitirSiCursoCompleto(ex.GetCapacitacionId(), userID)
	}()
}

// GET /api/mis-examenes
func (h *ExamenesHandler) ListMisExamenes(ctx *gin.Context) {
	resp, err := h.c.Examenes.ListMisExamenes(ctx.Request.Context(), &examenespb.UserRequest{
		UserId: ctx.GetString(middleware.CtxUserID),
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, resp.Examenes)
}

// GET /api/examenes/:id
func (h *ExamenesHandler) GetExamen(ctx *gin.Context) {
	resp, err := h.c.Examenes.GetExamen(ctx.Request.Context(), &examenespb.ExamenUserRequest{
		ExamenId: ctx.Param("id"),
		UserId:   ctx.GetString(middleware.CtxUserID),
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, resp)
}

// POST /api/examenes/:id/submit
func (h *ExamenesHandler) SubmitExamen(ctx *gin.Context) {
	bodyBytes, err := io.ReadAll(ctx.Request.Body)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "cuerpo inválido"})
		return
	}

	type itemResp struct {
		PreguntaID     string `json:"pregunta_id"`
		OpcionID       string `json:"opcion_id"`
		RespuestaTexto string `json:"respuesta_texto"`
	}

	var items []itemResp
	if err := json.Unmarshal(bodyBytes, &items); err != nil {
		var wrapper struct {
			Respuestas []itemResp `json:"respuestas"`
		}
		if err2 := json.Unmarshal(bodyBytes, &wrapper); err2 != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"error": "formato de respuestas inválido"})
			return
		}
		items = wrapper.Respuestas
	}

	var respuestas []*examenespb.RespuestaInput
	for _, r := range items {
		respuestas = append(respuestas, &examenespb.RespuestaInput{
			PreguntaId:     r.PreguntaID,
			OpcionId:       r.OpcionID,
			RespuestaTexto: r.RespuestaTexto,
		})
	}
	md := metadata.Pairs("x-user-name", examenesASCII(ctx.GetString(middleware.CtxUserName)))
	grpcCtx := metadata.NewOutgoingContext(ctx.Request.Context(), md)
	resp, err := h.c.Examenes.SubmitExamen(grpcCtx, &examenespb.SubmitRequest{
		ExamenId:   ctx.Param("id"),
		UserId:     ctx.GetString(middleware.CtxUserID),
		Respuestas: respuestas,
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	if resp.GetAprobado() {
		h.alAprobar(ctx.Param("id"), ctx.GetString(middleware.CtxUserID))
	}
	ctx.JSON(http.StatusOK, resp)
}

// ── Instructor ────────────────────────────────────────────────────────────────

// cursosQueRevisa devuelve los cursos que este instructor puede revisar.
//
// Son los suyos MÁS los que el administrador le asignó. La lista se calcula en
// cursos-service, dueño de `curso_instructores`, y hace falta aquí porque
// examenes-service tiene su propia base y no puede consultar esa tabla.
//
// Ante un fallo devuelve nil y no corta: sin la lista, el instructor ve solo sus
// propios exámenes —que es el comportamiento de siempre— en lugar de una
// pantalla rota. Perder un permiso añadido es preferible a perder el panel.
func (h *ExamenesHandler) cursosQueRevisa(ctx *gin.Context, instructorID string) []string {
	resp, err := h.c.Cursos.InstructorListCapacitaciones(ctx.Request.Context(),
		&cursospb.UserRequest{UserId: instructorID})
	if err != nil || resp == nil {
		return nil
	}
	ids := make([]string, 0, len(resp.Cursos))
	for _, c := range resp.Cursos {
		ids = append(ids, c.Id)
	}
	return ids
}

// GET /api/instructor/examenes
func (h *ExamenesHandler) InstructorListExamenes(ctx *gin.Context) {
	userID := ctx.GetString(middleware.CtxUserID)
	resp, err := h.c.Examenes.InstructorListExamenes(ctx.Request.Context(), &examenespb.UserRequest{
		UserId: userID,
		// Con esto aparecen también los exámenes enlazados a un curso que le
		// asignaron para revisar, aunque los haya creado otra persona.
		CapacitacionIds: h.cursosQueRevisa(ctx, userID),
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, resp.Examenes)
}

// DELETE /api/instructor/examenes/:id
func (h *ExamenesHandler) InstructorDeleteExamen(ctx *gin.Context) {
	_, err := h.c.Examenes.InstructorDeleteExamen(ctx.Request.Context(), &examenespb.ExamenRequest{
		ExamenId: ctx.Param("id"),
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// GET /api/instructor/examenes/:id/resultados
func (h *ExamenesHandler) InstructorGetResultados(ctx *gin.Context) {
	examenID := ctx.Param("id")
	userID := ctx.GetString(middleware.CtxUserID)
	resp, err := h.c.Examenes.InstructorGetResultados(ctx.Request.Context(), &examenespb.ExamenRequest{
		ExamenId: examenID,
		// Sin estos dos campos el servicio no comprobaba nada y cualquier
		// instructor podía leer las notas de los alumnos de otro probando
		// identificadores de examen.
		UserId:          userID,
		CapacitacionIds: h.cursosQueRevisa(ctx, userID),
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}

	exResp, _ := h.c.Examenes.GetExamen(ctx.Request.Context(), &examenespb.ExamenUserRequest{
		ExamenId: examenID,
	})
	var puntajeMax float64 = 10.0
	if exResp != nil {
		puntajeMax = 0
		for _, p := range exResp.Preguntas {
			puntajeMax += p.Valor
		}
		if puntajeMax == 0 {
			puntajeMax = 10.0
		}
	}

	out := make([]gin.H, 0, len(resp.Resultados))
	for _, r := range resp.Resultados {
		nombre := r.UserName
		if nombre == "" {
			nombre = "Estudiante"
		}
		fecha := r.SubmittedAt
		if fecha == "" {
			fecha = time.Now().Format(time.RFC3339)
		}
		out = append(out, gin.H{
			"user_id":       r.UserId,
			"nombre":        nombre,
			"user_name":     nombre,
			"email":         "",
			"puntaje":       r.Puntaje,
			"puntaje_max":   puntajeMax,
			"porcentaje":    r.Porcentaje,
			"respondido_at": fecha,
			"submitted_at":  fecha,
		})
	}

	ctx.JSON(http.StatusOK, out)
}

// GET /api/instructor/examenes/:id/resultados/:user_id
func (h *ExamenesHandler) InstructorGetRespuestasUsuario(ctx *gin.Context) {
	examenID := ctx.Param("id")
	userID := ctx.Param("user_id")

	// Autorización: este endpoint no la tenía y devolvía las respuestas de
	// cualquier alumno a cualquier instructor que conociera los ids. Se reutiliza
	// la comprobación de InstructorGetResultados (dueño del examen o revisor del
	// curso; NotFound si no) en lugar de duplicar la regla aquí.
	instructorID := ctx.GetString(middleware.CtxUserID)
	if _, err := h.c.Examenes.InstructorGetResultados(ctx.Request.Context(), &examenespb.ExamenRequest{
		ExamenId:        examenID,
		UserId:          instructorID,
		CapacitacionIds: h.cursosQueRevisa(ctx, instructorID),
	}); err != nil {
		grpcToHTTP(ctx, err)
		return
	}

	resp, err := h.c.Examenes.InstructorGetRespuestasUsuario(ctx.Request.Context(), &examenespb.RespuestasUsuarioRequest{
		ExamenId: examenID,
		UserId:   userID,
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}

	exResp, err := h.c.Examenes.GetExamen(ctx.Request.Context(), &examenespb.ExamenUserRequest{
		ExamenId: examenID,
		UserId:   userID,
	})
	if err != nil {
		// Antes se descartaba: la respuesta salía sin texto de las opciones y la
		// pantalla mostraba "Sin respuesta" sin ninguna pista del motivo.
		slog.Error("InstructorGetRespuestasUsuario: no se pudo leer el examen",
			"examen_id", examenID, "error", err)
		grpcToHTTP(ctx, err)
		return
	}

	ansMap :=make(map[string]*examenespb.RespuestaDetalle)
	if resp != nil {
		for _, ans := range resp.Respuestas {
			ansMap[ans.PreguntaId] = ans
		}
	}

	if exResp == nil || len(exResp.Preguntas) == 0 {
		if resp != nil {
			ctx.JSON(http.StatusOK, resp.Respuestas)
			return
		}
		ctx.JSON(http.StatusOK, []gin.H{})
		return
	}

	out := make([]gin.H, 0, len(exResp.Preguntas))
	for _, q := range exResp.Preguntas {
		ans, ok := ansMap[q.Id]
		respuestaDada := ""
		esCorrecta := false
		if ok {
			respuestaDada = ans.RespuestaTexto
			esCorrecta = ans.EsCorrecta
		}

		respuestaCorrecta := ""
		for _, opt := range q.Opciones {
			if opt.EsCorrecta {
				respuestaCorrecta = opt.Texto
			}
			if ok && ans.OpcionId == opt.Id && respuestaDada == "" {
				respuestaDada = opt.Texto
			}
		}

		out = append(out, gin.H{
			"pregunta_id":        q.Id,
			"texto":              q.Texto,
			"pregunta_texto":     q.Texto,
			"tipo":               q.Tipo,
			"valor":              q.Valor,
			"es_correcta":        esCorrecta,
			"respuesta_dada":     respuestaDada,
			"respuesta_texto":    respuestaDada,
			"respuesta_correcta": respuestaCorrecta,
		})
	}

	ctx.JSON(http.StatusOK, out)
}

// GET /api/instructor/examenes/:id/resultados/:user_id/intentos
//
// Historial de envíos de un alumno: cuántas veces lo presentó y cómo evolucionó.
// Mismo permiso que el detalle de respuestas: dueño del examen o revisor del curso.
func (h *ExamenesHandler) InstructorGetIntentos(ctx *gin.Context) {
	examenID := ctx.Param("id")
	instructorID := ctx.GetString(middleware.CtxUserID)

	if _, err := h.c.Examenes.InstructorGetResultados(ctx.Request.Context(), &examenespb.ExamenRequest{
		ExamenId:        examenID,
		UserId:          instructorID,
		CapacitacionIds: h.cursosQueRevisa(ctx, instructorID),
	}); err != nil {
		grpcToHTTP(ctx, err)
		return
	}

	resp, err := h.c.Examenes.InstructorGetIntentos(ctx.Request.Context(), &examenespb.RespuestasUsuarioRequest{
		ExamenId: examenID,
		UserId:   ctx.Param("user_id"),
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	// Se arma a mano: el JSON del mensaje omite los campos en cero, y un intento
	// con 0 puntos o sin aprobar es justo lo que el instructor quiere ver.
	out := make([]gin.H, 0, len(resp.GetIntentos()))
	for _, i := range resp.GetIntentos() {
		out = append(out, gin.H{
			"numero":              i.GetNumero(),
			"puntaje":             i.GetPuntaje(),
			"puntaje_max":         i.GetPuntajeMax(),
			"porcentaje":          i.GetPorcentaje(),
			"calificacion_minima": i.GetCalificacionMinima(),
			"aprobado":            i.GetAprobado(),
			"created_at":          i.GetCreatedAt(),
		})
	}
	ctx.JSON(http.StatusOK, out)
}

// POST /api/instructor/examenes
func (h *ExamenesHandler) InstructorCreateExamen(ctx *gin.Context) {
	var body struct {
		Title          string `json:"title"    binding:"required"`
		Description    string `json:"description"`
		CapacitacionID string `json:"capacitacion_id"`
		Preguntas      []struct {
			Texto    string  `json:"texto"`
			Tipo     string  `json:"tipo"`
			Valor    float64 `json:"valor"`
			Orden    int32   `json:"orden"`
			Opciones []struct {
				Texto      string `json:"texto"`
				EsCorrecta bool   `json:"es_correcta"`
			} `json:"opciones"`
		} `json:"preguntas"`

		// Porcentaje mínimo para aprobar, de 1 a 100. Vacío: al crear se usa 80 y
		// al editar se conserva la actual.
		CalificacionMinima float64 `json:"calificacion_minima"`
	}
	if err := ctx.ShouldBindJSON(&body); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if !validarMinima(body.CalificacionMinima) {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "la calificación mínima debe estar entre 1 y 100"})
		return
	}
	var preguntas []*examenespb.PreguntaInput
	for _, p := range body.Preguntas {
		var opciones []*examenespb.OpcionInput
		for _, o := range p.Opciones {
			opciones = append(opciones, &examenespb.OpcionInput{Texto: o.Texto, EsCorrecta: o.EsCorrecta})
		}
		preguntas = append(preguntas, &examenespb.PreguntaInput{
			Texto: p.Texto, Tipo: p.Tipo, Valor: p.Valor, Orden: p.Orden, Opciones: opciones,
		})
	}
	resp, err := h.c.Examenes.InstructorCreateExamen(ctx.Request.Context(), &examenespb.CreateExamenRequest{
		UserId:         ctx.GetString(middleware.CtxUserID),
		Title:          body.Title,
		Description:    body.Description,
		CapacitacionId: body.CapacitacionID,
		Preguntas:      preguntas,
		// 0 = no indicada; el servicio decide el valor por defecto.
		CalificacionMinima: body.CalificacionMinima,
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, resp)
}

// GET /api/instructor/examenes/:id
//
// El examen tal como lo necesita el formulario de edición: con `es_correcta` y
// con el número de respuestas ya registradas en cada pregunta.
func (h *ExamenesHandler) InstructorGetExamen(ctx *gin.Context) {
	resp, err := h.c.Examenes.InstructorGetExamen(ctx.Request.Context(), &examenespb.ExamenUserRequest{
		ExamenId: ctx.Param("id"),
		// El servicio comprueba con esto que el examen sea suyo. El middleware
		// solo valida el ROL, así que sin esta comprobación bastaría cambiar el
		// id de la URL para abrir el de otro instructor.
		UserId: ctx.GetString(middleware.CtxUserID),
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, resp)
}

// PUT /api/instructor/examenes/:id
//
// Los `id` de pregunta y de opción son opcionales y significan algo concreto:
// si vienen, esa fila ya existe y se actualiza en su sitio; si faltan, es
// nueva. Lo que no llega en la lista se borra. Así, editar la redacción de una
// pregunta no destruye las respuestas de quien ya presentó el examen.
func (h *ExamenesHandler) InstructorUpdateExamen(ctx *gin.Context) {
	var body struct {
		Title          string `json:"title"    binding:"required"`
		Description    string `json:"description"`
		CapacitacionID string `json:"capacitacion_id"`
		Preguntas      []struct {
			ID       string  `json:"id"`
			Texto    string  `json:"texto"`
			Tipo     string  `json:"tipo"`
			Valor    float64 `json:"valor"`
			Orden    int32   `json:"orden"`
			Opciones []struct {
				ID         string `json:"id"`
				Texto      string `json:"texto"`
				EsCorrecta bool   `json:"es_correcta"`
			} `json:"opciones"`
		} `json:"preguntas"`

		// Porcentaje mínimo para aprobar, de 1 a 100. Vacío: al crear se usa 80 y
		// al editar se conserva la actual.
		CalificacionMinima float64 `json:"calificacion_minima"`
	}
	if err := ctx.ShouldBindJSON(&body); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if !validarMinima(body.CalificacionMinima) {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "la calificación mínima debe estar entre 1 y 100"})
		return
	}

	preguntas := make([]*examenespb.PreguntaInput, 0, len(body.Preguntas))
	for _, p := range body.Preguntas {
		opciones := make([]*examenespb.OpcionInput, 0, len(p.Opciones))
		for _, o := range p.Opciones {
			opciones = append(opciones, &examenespb.OpcionInput{
				Id: o.ID, Texto: o.Texto, EsCorrecta: o.EsCorrecta,
			})
		}
		preguntas = append(preguntas, &examenespb.PreguntaInput{
			Id: p.ID, Texto: p.Texto, Tipo: p.Tipo,
			Valor: p.Valor, Orden: p.Orden, Opciones: opciones,
		})
	}

	resp, err := h.c.Examenes.InstructorUpdateExamen(ctx.Request.Context(), &examenespb.UpdateExamenRequest{
		ExamenId:       ctx.Param("id"),
		UserId:         ctx.GetString(middleware.CtxUserID),
		Title:          body.Title,
		Description:    body.Description,
		CapacitacionId: body.CapacitacionID,
		Preguntas:      preguntas,
		// 0 = no indicada; el servicio decide el valor por defecto.
		CalificacionMinima: body.CalificacionMinima,
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, resp)
}

// ── Admin ─────────────────────────────────────────────────────────────────────

// GET /api/admin/examenes
func (h *ExamenesHandler) AdminListExamenes(ctx *gin.Context) {
	resp, err := h.c.Examenes.AdminListExamenes(ctx.Request.Context(), &examenespb.EmptyRequest{})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, resp.Examenes)
}

// DELETE /api/admin/examenes/:id
func (h *ExamenesHandler) AdminDeleteExamen(ctx *gin.Context) {
	_, err := h.c.Examenes.AdminDeleteExamen(ctx.Request.Context(), &examenespb.ExamenRequest{
		ExamenId: ctx.Param("id"),
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// POST /api/admin/examenes
func (h *ExamenesHandler) AdminCreateExamen(ctx *gin.Context) {
	var body struct {
		Title          string `json:"title"    binding:"required"`
		Description    string `json:"description"`
		CapacitacionID string `json:"capacitacion_id"`
		Preguntas      []struct {
			Texto    string  `json:"texto"`
			Tipo     string  `json:"tipo"`
			Valor    float64 `json:"valor"`
			Orden    int32   `json:"orden"`
			Opciones []struct {
				Texto      string `json:"texto"`
				EsCorrecta bool   `json:"es_correcta"`
			} `json:"opciones"`
		} `json:"preguntas"`

		// Porcentaje mínimo para aprobar, de 1 a 100. Vacío: al crear se usa 80 y
		// al editar se conserva la actual.
		CalificacionMinima float64 `json:"calificacion_minima"`
	}
	if err := ctx.ShouldBindJSON(&body); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if !validarMinima(body.CalificacionMinima) {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "la calificación mínima debe estar entre 1 y 100"})
		return
	}
	var preguntas []*examenespb.PreguntaInput
	for _, p := range body.Preguntas {
		var opciones []*examenespb.OpcionInput
		for _, o := range p.Opciones {
			opciones = append(opciones, &examenespb.OpcionInput{Texto: o.Texto, EsCorrecta: o.EsCorrecta})
		}
		preguntas = append(preguntas, &examenespb.PreguntaInput{
			Texto: p.Texto, Tipo: p.Tipo, Valor: p.Valor, Orden: p.Orden, Opciones: opciones,
		})
	}
	resp, err := h.c.Examenes.AdminCreateExamen(ctx.Request.Context(), &examenespb.CreateExamenRequest{
		UserId:         ctx.GetString(middleware.CtxUserID),
		Title:          body.Title,
		Description:    body.Description,
		CapacitacionId: body.CapacitacionID,
		Preguntas:      preguntas,
		// 0 = no indicada; el servicio decide el valor por defecto.
		CalificacionMinima: body.CalificacionMinima,
	})
	if err != nil {
		grpcToHTTP(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, resp)
}
