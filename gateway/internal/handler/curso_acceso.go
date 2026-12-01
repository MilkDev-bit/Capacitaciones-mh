package handler

import (
	"context"
	"log/slog"
	"net/http"

	"Prueba-Go/gateway/internal/middleware"
	cursospb "Prueba-Go/gen/cursos"
	leccionespb "Prueba-Go/gen/lecciones"

	"github.com/gin-gonic/gin"
)

// Permisos sobre un curso en las rutas /api/instructor/capacitaciones/:id/...
//
// InstructorMW solo comprueba el ROL (instructor o admin). Sin nada más, cualquier
// instructor podía leer y editar los módulos, lecciones, preguntas y entregas de
// cualquier curso con solo conocer su id, que viaja en la URL. Y un revisor
// —asignado para calificar, no para editar— tenía los mismos permisos de edición
// que el dueño.
//
// La regla vive en el gateway, no en lecciones-service, porque el dueño y los
// revisores son datos de cursos-service y lecciones tiene su propia base: no hay
// forma de consultarlos con un JOIN. Se reutiliza InstructorListCapacitaciones,
// que ya devuelve los cursos propios y los asignados para revisar.

// rolEnCurso ordena los niveles de acceso de menor a mayor para poder comparar
// con `<`.
type rolEnCurso int

const (
	sinAcceso rolEnCurso = iota
	// revisor puede ver el avance y calificar, pero no modificar el contenido.
	revisor
	// dueno es el instructor del curso: edita todo.
	dueno
)

// rolDeCursos decide qué es userID respecto a cursoID dentro de los cursos que
// cursos-service le devolvió. Un id vacío o un curso ausente es sinAcceso:
// cualquier duda niega.
func rolDeCursos(userID, cursoID string, cursos []*cursospb.CursoResponse) rolEnCurso {
	if userID == "" || cursoID == "" {
		return sinAcceso
	}
	for _, c := range cursos {
		if c.GetId() != cursoID {
			continue
		}
		if c.GetInstructorId() == userID {
			return dueno
		}
		return revisor
	}
	return sinAcceso
}

func (h *LeccionesHandler) rolEnCurso(ctx context.Context, userID, cursoID string) (rolEnCurso, error) {
	resp, err := h.c.Cursos.InstructorListCapacitaciones(ctx, &cursospb.UserRequest{UserId: userID})
	if err != nil {
		return sinAcceso, err
	}
	return rolDeCursos(userID, cursoID, resp.GetCursos()), nil
}

// CursoPropio exige ser el dueño del curso de la URL (`:id`). Para todo lo que
// modifica contenido.
func (h *LeccionesHandler) CursoPropio() gin.HandlerFunc { return h.exigirRol(dueno) }

// CursoRevisable exige ser dueño o revisor. Para las lecturas del panel de
// revisión: árbol, lecciones, preguntas y entregas.
func (h *LeccionesHandler) CursoRevisable() gin.HandlerFunc { return h.exigirRol(revisor) }

func (h *LeccionesHandler) exigirRol(minimo rolEnCurso) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		// El admin administra todo el catálogo.
		if ctx.GetString(middleware.CtxUserRole) == "admin" {
			ctx.Next()
			return
		}
		userID := ctx.GetString(middleware.CtxUserID)
		rol, err := h.rolEnCurso(ctx.Request.Context(), userID, ctx.Param("id"))
		if err != nil {
			// Si no se puede verificar, se niega: un permiso que se concede
			// porque la comprobación falló no es un permiso.
			slog.Error("no se pudo verificar el permiso sobre el curso",
				"user_id", userID, "curso_id", ctx.Param("id"), "error", err)
			ctx.AbortWithStatusJSON(http.StatusServiceUnavailable,
				gin.H{"error": "no se pudo verificar el permiso, intenta de nuevo"})
			return
		}
		if rol < minimo {
			// 404 y no 403: confirmar que el curso existe permitiría enumerarlos.
			ctx.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "capacitación no encontrada"})
			return
		}
		ctx.Next()
	}
}

// idsDelCurso son los identificadores que el árbol de un curso contiene.
type idsDelCurso struct {
	modulos    map[string]bool
	submodulos map[string]bool
	lecciones  map[string]bool
}

func idsDelArbol(t *leccionespb.CursoTreeResponse) idsDelCurso {
	ids := idsDelCurso{
		modulos:    map[string]bool{},
		submodulos: map[string]bool{},
		lecciones:  map[string]bool{},
	}
	for _, l := range t.GetLecciones() {
		ids.lecciones[l.GetId()] = true
	}
	for _, m := range t.GetModulos() {
		ids.modulos[m.GetId()] = true
		for _, l := range m.GetLecciones() {
			ids.lecciones[l.GetId()] = true
		}
		for _, s := range m.GetSubmodulos() {
			ids.submodulos[s.GetId()] = true
			for _, l := range s.GetLecciones() {
				ids.lecciones[l.GetId()] = true
			}
		}
	}
	return ids
}

// contiene dice si cada identificador NO vacío pertenece al curso. Los vacíos se
// ignoran: una lección "suelta" no tiene módulo.
func (ids idsDelCurso) contiene(moduloID, submoduloID, leccionID string) bool {
	if moduloID != "" && !ids.modulos[moduloID] {
		return false
	}
	if submoduloID != "" && !ids.submodulos[submoduloID] {
		return false
	}
	if leccionID != "" && !ids.lecciones[leccionID] {
		return false
	}
	return true
}

// pertenecenAlCurso comprueba contra el árbol real del curso que los ids dados
// son suyos.
//
// Es la segunda mitad del permiso. Comprobar que el instructor es dueño del
// curso `:id` no basta: lecciones-service actualiza y borra por el id del
// módulo o la lección a secas, sin mirar a qué curso pertenece. Quien es dueño
// del curso A podía mandar `/capacitaciones/A/lecciones/<id de una lección del
// curso B>` y borrarla.
func (h *LeccionesHandler) pertenecenAlCurso(ctx context.Context, cursoID, moduloID, submoduloID, leccionID string) (bool, error) {
	if moduloID == "" && submoduloID == "" && leccionID == "" {
		return true, nil
	}
	tree, err := h.c.Lecciones.InstructorGetCursoTree(ctx, &leccionespb.CursoRequest{CursoId: cursoID})
	if err != nil {
		return false, err
	}
	return idsDelArbol(tree).contiene(moduloID, submoduloID, leccionID), nil
}

// preguntaPerteneceAlCurso es lo mismo para preguntas intermedias, que no
// forman parte del árbol.
func (h *LeccionesHandler) preguntaPerteneceAlCurso(ctx context.Context, cursoID, preguntaID string) (bool, error) {
	if preguntaID == "" {
		return true, nil
	}
	resp, err := h.c.Lecciones.InstructorListPreguntasIntermedias(ctx, &leccionespb.CursoRequest{CursoId: cursoID})
	if err != nil {
		return false, err
	}
	for _, p := range resp.GetPreguntas() {
		if p.GetId() == preguntaID {
			return true, nil
		}
	}
	return false, nil
}

// RecursosDelCurso rechaza la petición si algún `:modulo_id`, `:submodulo_id`,
// `:leccion_id` o `:pregunta_id` de la URL no pertenece al curso `:id`.
//
// Va después de CursoPropio. Las rutas sin esos parámetros pasan sin consulta.
func (h *LeccionesHandler) RecursosDelCurso() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		cursoID := ctx.Param("id")
		moduloID := ctx.Param("modulo_id")
		submoduloID := ctx.Param("submodulo_id")
		leccionID := ctx.Param("leccion_id")
		preguntaID := ctx.Param("pregunta_id")

		ok, err := h.pertenecenAlCurso(ctx.Request.Context(), cursoID, moduloID, submoduloID, leccionID)
		if err == nil && ok {
			ok, err = h.preguntaPerteneceAlCurso(ctx.Request.Context(), cursoID, preguntaID)
		}
		if err != nil {
			slog.Error("no se pudo verificar que el recurso pertenece al curso",
				"curso_id", cursoID, "error", err)
			ctx.AbortWithStatusJSON(http.StatusServiceUnavailable,
				gin.H{"error": "no se pudo verificar el permiso, intenta de nuevo"})
			return
		}
		if !ok {
			ctx.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "recurso no encontrado"})
			return
		}
		ctx.Next()
	}
}

// jerarquiaValida comprueba que el módulo y el submódulo recibidos en el cuerpo
// de la petición pertenecen al curso `:id`, y responde por sí misma si no.
// Devuelve false cuando el handler debe detenerse.
func (h *LeccionesHandler) jerarquiaValida(ctx *gin.Context, moduloID, submoduloID string) bool {
	ok, err := h.pertenecenAlCurso(ctx.Request.Context(), ctx.Param("id"), moduloID, submoduloID, "")
	if err != nil {
		slog.Error("no se pudo verificar el módulo del curso", "curso_id", ctx.Param("id"), "error", err)
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "no se pudo verificar el permiso, intenta de nuevo"})
		return false
	}
	if !ok {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "el módulo o submódulo no pertenece a esta capacitación"})
		return false
	}
	return true
}
