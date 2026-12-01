// Package router registra todas las rutas HTTP del gateway.
// main.go solo inyecta dependencias y llama a router.New().
package router

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"Prueba-Go/gateway/internal/config"
	"Prueba-Go/gateway/internal/handler"
	"Prueba-Go/gateway/internal/middleware"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

// Deps agrupa todos los handlers y middlewares que necesita el router.
type Deps struct {
	Cfg          *config.Config
	AuthH        *handler.AuthHandler
	UsuariosH    *handler.UsuariosHandler
	CursosH      *handler.CursosHandler
	LeccionesH   *handler.LeccionesHandler
	ExamenesH    *handler.ExamenesHandler
	ForosH       *handler.ForosHandler
	MensajesH    *handler.MensajesHandler
	LlamadasH    *handler.LlamadasHandler
	WsH          *handler.WsHandler
	PresignH     *handler.PresignHandler
	DC3H         *handler.DC3Handler
	R2H          *handler.R2Handler
	AuthMW       gin.HandlerFunc
	InstructorMW gin.HandlerFunc
	AdminMW      gin.HandlerFunc
}

// New construye y devuelve el engine de Gin con todas las rutas registradas.
func New(d Deps) *gin.Engine {
	r := gin.Default()
	r.MaxMultipartMemory = 100 << 20

	_ = r.SetTrustedProxies(nil)

	r.Use(cors.New(cors.Config{
		AllowOrigins:     d.Cfg.AllowedOrigins,
		AllowMethods:     []string{"GET", "POST", "PUT", "DELETE", "OPTIONS", "PATCH"},
		AllowHeaders:     []string{"Content-Type", "Authorization"},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	}))

	// Cabeceras de seguridad
	r.Use(func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		if !strings.HasPrefix(c.Request.URL.Path, "/uploads/documents/") {
			c.Header("X-Frame-Options", "SAMEORIGIN")
		}
		c.Header("X-XSS-Protection", "1; mode=block")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Next()
	})

	distDir := "/frontend/dist"

	// Si ejecutas en desarrollo local y la carpeta /frontend/dist no existe, cae a la ruta relativa
	if _, err := os.Stat(distDir); os.IsNotExist(err) {
		distDir = "./frontend/dist"
	}

	r.Static("/assets", distDir+"/assets")
	r.StaticFile("/favicon.png", distDir+"/favicon.png")
	r.StaticFile("/favicon.ico", distDir+"/favicon.ico")
	r.StaticFile("/logo-capacitaciones.png", distDir+"/logo-capacitaciones.png")
	r.StaticFile("/", distDir+"/index.html")

	r.NoRoute(func(c *gin.Context) {
		p := c.Request.URL.Path

		// Bloqueo de rutas sensibles
		for _, prefix := range []string{"/.git", "/.env", "/actuator"} {
			if strings.HasPrefix(p, prefix) {
				c.AbortWithStatus(http.StatusNotFound)
				return
			}
		}

		// Si la petición corresponde a un archivo físico en la carpeta dist (imágenes, icons, etc.)
		filePath := filepath.Join(distDir, filepath.Clean(p))
		if info, err := os.Stat(filePath); err == nil && !info.IsDir() {
			c.File(filePath)
			return
		}

		// Fallback SPA: devolver index.html para que Vue Router maneje la vista
		c.File(distDir + "/index.html")
	})

	api := r.Group("/api")
	api.Use(middleware.NewRateLimiter(300, 50).Handler()) // Global Anti-DDoS (300 req/min, ráfaga 50)
	{
		api.GET("/health", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })

		// ── Auth (protección estricta contra fuerza bruta) ────────────────────
		authStrict := api.Group("/", middleware.NewRateLimiter(20, 5).Handler())
		authStrict.POST("/register", d.AuthH.Register)
		authStrict.POST("/login", d.AuthH.Login)
		authStrict.POST("/forgot-password", d.AuthH.ForgotPassword)
		// Verificación de correo — públicas: el usuario aún no tiene sesión.
		// Van bajo authStrict porque son adivinables por fuerza bruta (6 dígitos)
		// y porque el reenvío podría usarse para spamear buzones ajenos.
		authStrict.POST("/verify-email", d.AuthH.VerifyEmail)
		authStrict.POST("/resend-verification", d.AuthH.ResendVerification)

		api.POST("/logout", d.AuthH.Logout)
		api.POST("/reset-password", d.AuthH.ResetPassword)

		// ── Público ───────────────────────────────────────────────────────────
		api.GET("/preview-curso/:codigo", d.CursosH.PreviewCurso)
		api.GET("/cursos-publicos", d.CursosH.ListCursosPublicos)
		api.GET("/cursos-publicos/:id", d.CursosH.GetCursoPublico)
		// Catálogo de planes: público, alimenta la página de precios.
		api.GET("/planes", d.CursosH.ListPlanes)
		// Verificación de constancias DC-3 por folio.
		//
		// Público a propósito: lo usa quien RECIBE una constancia en papel —un
		// patrón, un inspector— y no tiene por qué tener cuenta aquí. Devuelve
		// solo nombre, curso, empresa y fecha; ni datos personales ni el archivo.
		api.GET("/constancias/verificar/:folio", d.DC3H.VerificarConstancia)
		// Stripe webhook — debe ser público y sin AuthMW
		api.POST("/webhooks/stripe", d.CursosH.StripeWebhook)

		// ── Autenticado ───────────────────────────────────────────────────────
		auth := api.Group("/")
		auth.Use(d.AuthMW)
		{
			// Perfil
			auth.GET("/perfil", d.UsuariosH.GetPerfil)
			// Los contadores van aparte: /perfil lo pide el layout en CADA
			// página y antes arrastraba cinco llamadas gRPC en serie más una
			// por curso inscrito. En producción eran 16-17 segundos.
			auth.GET("/perfil/estadisticas", d.UsuariosH.GetEstadisticasPerfil)
			auth.PUT("/perfil", d.UsuariosH.UpdatePerfil)
			auth.POST("/perfil/avatar", d.UsuariosH.UploadAvatar)
			auth.POST("/perfil/cover", d.UsuariosH.UploadCover)
			// No hay ruta de auto-promoción a instructor. La había
			// (POST /perfil/become-instructor) y no validaba nada: cualquier
			// sesión válida podía ascenderse sola con una petición directa, sin
			// pasar por la UI. Los cambios de rol viven solo en
			// PATCH /admin/users/:id/role, que comprueba que quien llama sea admin.
			auth.GET("/usuarios/:id/perfil", d.UsuariosH.GetPublicPerfil)
			auth.GET("/usuarios/search", d.UsuariosH.SearchUsers)

			// Notificaciones
			auth.GET("/notificaciones", d.UsuariosH.ListNotificaciones)
			auth.POST("/notificaciones/marcar-leidas", d.UsuariosH.MarcarNotificacionesLeidas)

			// Cursos y capacitaciones
			auth.GET("/mis-capacitaciones", d.CursosH.ListMisCapacitaciones)
			auth.GET("/capacitaciones/:id", d.CursosH.GetCurso)
			auth.POST("/cursos/:id/inscripciones", d.CursosH.Inscribirse)
			auth.POST("/inscripciones", d.CursosH.UnirseConCodigo)
			auth.POST("/inscripciones-licencia", d.CursosH.UnirseConLicencia)
			auth.POST("/checkout-session", d.CursosH.CreateCheckoutSession)
			auth.POST("/checkout-session-b2b-direct", d.CursosH.CreateCheckoutSessionB2BDirect)
			auth.POST("/checkout-session-cart", d.CursosH.CreateCheckoutSessionCart)
			auth.POST("/verify-checkout-session", d.CursosH.VerifyCheckoutSession)
			auth.GET("/licencias-compradas", d.CursosH.ListLicenciasCompradas)
			auth.GET("/licencias/:id/invoice", d.CursosH.GetLicenciaInvoicePDF)
			auth.POST("/licencias/:id/enviar-accesos", d.CursosH.EnviarAccesosLicencia)
			auth.GET("/licencias/:id/invitaciones", d.CursosH.ListInvitacionesLicencia)

			// Suscripciones
			auth.GET("/mi-suscripcion", d.CursosH.GetMiSuscripcion)
			auth.POST("/suscripcion/checkout", d.CursosH.CrearCheckoutSuscripcion)
			auth.POST("/suscripcion/portal", d.CursosH.PortalFacturacion)
			auth.GET("/suscripcion/:id/asientos", d.CursosH.ListAsientos)
			auth.POST("/suscripcion/:id/asientos", d.CursosH.AsignarAsientos)
			auth.DELETE("/suscripcion/:id/asientos", d.CursosH.RevocarAsiento)

			// Lecciones — lista plana (compatibilidad)
			auth.GET("/capacitaciones/:id/lecciones", d.LeccionesH.GetLeccionesConProgreso)
			// Árbol completo Módulo → Submódulo → Lección
			auth.GET("/capacitaciones/:id/tree", d.LeccionesH.GetCursoTree)
			auth.POST("/lecciones/:leccion_id/completar", d.LeccionesH.MarcarLeccionCompleta)
			auth.POST("/lecciones/:leccion_id/progreso-video", d.LeccionesH.GuardarProgresoVideo)
			auth.GET("/capacitaciones/:id/intermedias", d.LeccionesH.GetPreguntasIntermedias)
			auth.POST("/capacitaciones/:id/intermedias/submit", d.LeccionesH.SubmitPreguntasIntermedias)
			auth.POST("/capacitaciones/:id/lecciones/:leccion_id/entrega", d.LeccionesH.SubmitEntregaActividad)
			auth.GET("/capacitaciones/:id/lecciones/:leccion_id/entrega", d.LeccionesH.GetEntregaActividadUsuario)

			// Gamificación
			auth.POST("/lecciones/:leccion_id/game-score", d.LeccionesH.SubmitGameScore)
			auth.GET("/capacitaciones/:id/leaderboard", d.LeccionesH.GetLeaderboard)
			auth.GET("/gamificacion/mis-puntos", d.LeccionesH.GetMisPuntos)
			auth.GET("/gamificacion/insignias", d.LeccionesH.GetMisInsignias)

			// Exámenes
			auth.GET("/mis-examenes", d.ExamenesH.ListMisExamenes)
			auth.GET("/examenes/:id", d.ExamenesH.GetExamen)
			auth.POST("/examenes/:id/submit", d.ExamenesH.SubmitExamen)

			// Constancias DC-3.
			//
			// La emisión es automática al completar el curso; estas rutas son
			// para capturar los datos que falten y para consultarlas después.
			auth.GET("/capacitaciones/:id/dc3", d.DC3H.EstadoConstancia)
			auth.POST("/capacitaciones/:id/dc3", d.DC3H.GuardarDatosYEmitir)
			auth.GET("/mis-constancias", d.DC3H.ListMisConstancias)

			// Cambio de contraseña desde el perfil.
			//
			// Dos pasos y con sesión: primero se pide el código al correo, luego
			// se envía junto a la contraseña nueva. Hasta ahora el perfil admitía
			// una contraseña sin comprobar nada —y el gateway la descartaba en
			// silencio—, así que una sesión robada bastaba para tomar la cuenta.
			auth.POST("/perfil/aviso", d.AuthH.AceptarAviso)
			auth.POST("/perfil/password/codigo", d.AuthH.SolicitarCambioPassword)
			auth.POST("/perfil/password", d.AuthH.CambiarPassword)

			// Presign
			auth.GET("/presign", d.PresignH.PresignUpload)

			// Foros
			auth.GET("/lecciones/:leccion_id/foro", d.ForosH.ListForoPosts)
			auth.POST("/lecciones/:leccion_id/foro", d.ForosH.CreateForoPost)
			auth.DELETE("/foro/posts/:post_id", d.ForosH.DeleteForoPost)
			auth.GET("/foro/posts/:post_id/comentarios", d.ForosH.ListForoComentarios)
			auth.POST("/foro/posts/:post_id/comentarios", d.ForosH.CreateForoComentario)
			auth.POST("/foro/posts/:post_id/reactions", d.ForosH.ToggleForoPostReaction)
			auth.POST("/foro/comentarios/:comentario_id/reactions", d.ForosH.ToggleForoComentarioReaction)

			// WebSocket tiempo real
			auth.GET("/ws", d.WsH.Handle)

			// Mensajes directos y grupos
			auth.GET("/mensajes/no-leidos", d.MensajesH.NoLeidos)
			auth.GET("/mensajes/conversaciones", d.MensajesH.ListConversaciones)
			auth.POST("/mensajes/leido/:msg_id", d.MensajesH.MarcarLeido)
			auth.POST("/mensajes/grupos", d.MensajesH.CreateGroup)
			auth.POST("/mensajes/grupos/:grupo_id/members", d.MensajesH.AddGroupMembers)
			auth.GET("/mensajes/grupos/:grupo_id/members", d.MensajesH.GetGroupMembers)
			// Ambas rutas de borrado llevan prefijo estático ("mensaje",
			// "conversacion") en vez de colgar de /:peer_id. Un mensaje y una
			// conversación se borran con el mismo verbo pero con un
			// identificador de naturaleza distinta, y dejarlos los dos en
			// DELETE /mensajes/:algo obligaría a adivinar cuál es cuál.
			auth.DELETE("/mensajes/mensaje/:msg_id", d.MensajesH.EliminarMensaje)
			auth.DELETE("/mensajes/conversacion/:peer_id", d.MensajesH.EliminarConversacion)
			auth.GET("/mensajes/:peer_id", d.MensajesH.GetMensajes)
			auth.POST("/mensajes/:peer_id", d.MensajesH.SendMensaje)

			// Videollamadas: la señalización (timbre, aceptar, colgar) viaja
			// por el WebSocket de arriba. Esta ruta solo emite el token con el
			// que el cliente entra a la sala ya negociada.
			auth.POST("/llamadas/token", d.LlamadasH.Token)

			// ── Instructor ────────────────────────────────────────────────────
			inst := auth.Group("/instructor")
			inst.Use(d.InstructorMW)
			{
				inst.GET("/capacitaciones", d.CursosH.InstructorListCapacitaciones)
				inst.POST("/capacitaciones", d.CursosH.InstructorCreateCapacitacion)
				inst.PUT("/capacitaciones/:id", d.CursosH.InstructorUpdateCapacitacion)
				inst.DELETE("/capacitaciones/:id", d.CursosH.InstructorDeleteCapacitacion)

				// Permisos sobre el curso de la URL. InstructorMW solo mira el rol; sin
				// esto cualquier instructor leía y editaba cualquier curso conociendo su
				// id. Ver handler/curso_acceso.go.
				//   · propio:    dueño del curso. Todo lo que modifica contenido.
				//   · revisable: dueño o revisor asignado. Lecturas del panel de revisión;
				//                el revisor califica pero no edita.
				//   · recursos:  los ids de módulo, submódulo, lección o pregunta de la URL
				//                pertenecen a ese curso.
				propio := d.LeccionesH.CursoPropio()
				revisable := d.LeccionesH.CursoRevisable()
				recursos := d.LeccionesH.RecursosDelCurso()

				// Lecciones — instructor
				inst.GET("/capacitaciones/:id/tree", revisable, d.LeccionesH.InstructorGetCursoTree)
				inst.GET("/capacitaciones/:id/lecciones", revisable, d.LeccionesH.InstructorListLecciones)
				inst.POST("/capacitaciones/:id/lecciones", propio, d.LeccionesH.InstructorCreateLeccion)
				inst.PUT("/capacitaciones/:id/lecciones/:leccion_id", propio, recursos, d.LeccionesH.InstructorUpdateLeccion)
				inst.DELETE("/capacitaciones/:id/lecciones/:leccion_id", propio, recursos, d.LeccionesH.InstructorDeleteLeccion)
				inst.PUT("/capacitaciones/:id/lecciones/reorder", propio, d.LeccionesH.InstructorReorderLecciones)

				// Módulos — instructor
				inst.POST("/capacitaciones/:id/modulos", propio, d.LeccionesH.InstructorCreateModulo)
				inst.PUT("/capacitaciones/:id/modulos/:modulo_id", propio, recursos, d.LeccionesH.InstructorUpdateModulo)
				inst.DELETE("/capacitaciones/:id/modulos/:modulo_id", propio, recursos, d.LeccionesH.InstructorDeleteModulo)
				inst.PUT("/capacitaciones/:id/modulos/reorder", propio, d.LeccionesH.InstructorReorderModulos)

				// Submódulos — instructor
				inst.POST("/capacitaciones/:id/modulos/:modulo_id/submodulos", propio, recursos, d.LeccionesH.InstructorCreateSubmodulo)
				inst.PUT("/capacitaciones/:id/modulos/:modulo_id/submodulos/:submodulo_id", propio, recursos, d.LeccionesH.InstructorUpdateSubmodulo)
				inst.DELETE("/capacitaciones/:id/modulos/:modulo_id/submodulos/:submodulo_id", propio, recursos, d.LeccionesH.InstructorDeleteSubmodulo)
				inst.PUT("/capacitaciones/:id/modulos/:modulo_id/submodulos/reorder", propio, recursos, d.LeccionesH.InstructorReorderSubmodulos)

				inst.PATCH("/capacitaciones/:id/toggle-public", d.CursosH.InstructorTogglePublic)
				inst.POST("/capacitaciones/:id/reset-codigo", d.CursosH.InstructorResetCodigo)
				inst.GET("/estudiantes", d.CursosH.InstructorListEstudiantes)

				// Seguimiento por curso. El servicio comprueba que la capacitación
				// sea de este instructor: el middleware solo valida el rol.
				inst.GET("/capacitaciones/:id/inscritos", d.CursosH.InstructorListInscritos)
				inst.GET("/capacitaciones/:id/inscritos/:user_id", d.CursosH.InstructorDetalleAlumno)
				// Empresa por defecto para las constancias: la que firma las de
				// los alumnos que no declaran patrón propio.
				inst.GET("/dc3-empresa", d.DC3H.GetEmpresaInstructor)
				inst.PUT("/dc3-empresa", d.DC3H.GuardarEmpresaInstructor)

				inst.GET("/users", d.UsuariosH.ListUsers)
				inst.POST("/asignar", d.CursosH.InstructorAsignar)

				inst.GET("/capacitaciones/:id/intermedias", revisable, d.LeccionesH.InstructorListPreguntasIntermedias)
				inst.POST("/capacitaciones/:id/intermedias", propio, d.LeccionesH.InstructorCreatePreguntaIntermedia)
				inst.DELETE("/capacitaciones/:id/intermedias/:pregunta_id", propio, recursos, d.LeccionesH.InstructorDeletePreguntaIntermedia)

				inst.GET("/capacitaciones/:id/entregas", revisable, d.LeccionesH.InstructorListEntregas)
				inst.GET("/capacitaciones/:id/lecciones/:leccion_id/entregas", revisable, recursos, d.LeccionesH.InstructorListEntregas)
				// Sin :id, así que el permiso lo resuelve el propio handler.
				inst.GET("/entregas", d.LeccionesH.InstructorListEntregas)

				inst.GET("/examenes", d.ExamenesH.InstructorListExamenes)
				inst.POST("/examenes", d.ExamenesH.InstructorCreateExamen)
				// El GET trae el examen con las respuestas correctas y con
				// cuánta gente contestó cada pregunta; es la vista de edición,
				// no la del alumno.
				inst.GET("/examenes/:id", d.ExamenesH.InstructorGetExamen)
				inst.PUT("/examenes/:id", d.ExamenesH.InstructorUpdateExamen)
				inst.DELETE("/examenes/:id", d.ExamenesH.InstructorDeleteExamen)
				inst.GET("/examenes/:id/resultados", d.ExamenesH.InstructorGetResultados)
				inst.GET("/examenes/:id/resultados/:user_id", d.ExamenesH.InstructorGetRespuestasUsuario)
				inst.GET("/examenes/:id/resultados/:user_id/intentos", d.ExamenesH.InstructorGetIntentos)
			}

			// ── Admin ─────────────────────────────────────────────────────────
			adm := auth.Group("/admin")
			adm.Use(d.AdminMW)
			{
				adm.GET("/users", d.UsuariosH.ListUsers)
				adm.PATCH("/users/:id/role", d.UsuariosH.AdminUpdateRole)
				adm.POST("/users/:id/revoke-sessions", d.UsuariosH.RevokeUserSessions)

				adm.GET("/dashboard/stats", d.CursosH.GetAdminDashboardStats)

				// Panel financiero. Sale de lo que se cobró de verdad
				// (ordenes + suscripcion_facturas), no del precio de catálogo.
				adm.GET("/finanzas", d.CursosH.GetFinanzasAdmin)
				// Trae de Stripe la comisión de los cobros que aún no la tienen.
				// Idempotente: se llama hasta que "restantes" da cero.
				adm.POST("/comisiones/rellenar", d.CursosH.RellenarComisiones)

				adm.GET("/licencias", d.CursosH.AdminListLicenciasEmpresas)

				// Comprueba que el conversor a PDF responde. Devuelve el error
				// de red entero, que es lo que el panel de logs recorta.
				adm.GET("/diagnostico/gotenberg", d.DC3H.DiagnosticoGotenberg)
				// Escribe y borra un objeto de prueba. Es la única forma de ver
				// el error real de R2: el que llega al navegador viene disfrazado
				// de fallo de CORS porque las respuestas de error de R2 no llevan
				// cabeceras CORS.
				adm.GET("/diagnostico/r2", d.R2H.DiagnosticoR2)

				adm.GET("/capacitaciones", d.CursosH.AdminListCapacitaciones)

				// Instructores que REVISAN un curso. Distinto del dueño: ven el
				// avance de los alumnos y los resultados de los exámenes, y no
				// pueden editar ni borrar el curso.
				adm.GET("/capacitaciones/:id/instructores", d.CursosH.ListInstructoresDeCurso)
				adm.POST("/capacitaciones/:id/instructores", d.CursosH.AsignarInstructorACurso)
				adm.DELETE("/capacitaciones/:id/instructores/:instructor_id", d.CursosH.QuitarInstructorDeCurso)
				adm.POST("/asignar", d.CursosH.AdminAsignar)
				adm.DELETE("/asignar/:id", d.CursosH.AdminDesAsignar)

				adm.POST("/capacitaciones", d.CursosH.AdminCreateCapacitacion)
				adm.PUT("/capacitaciones/:id", d.CursosH.AdminUpdateCapacitacion)
				adm.DELETE("/capacitaciones/:id", d.CursosH.AdminDeleteCapacitacion)
				adm.POST("/capacitaciones/:id/reset-codigo", d.CursosH.AdminResetCodigo)
				adm.GET("/asignaciones", d.CursosH.AdminListAsignaciones)

				adm.GET("/examenes", d.ExamenesH.AdminListExamenes)
				adm.POST("/examenes", d.ExamenesH.AdminCreateExamen)
				adm.DELETE("/examenes/:id", d.ExamenesH.AdminDeleteExamen)
			}
		}
	}

	return r
}
