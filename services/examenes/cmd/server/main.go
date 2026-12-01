// examenes-service: gestiona exámenes, preguntas, envío y calificaciones.
package main

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"

	examenespb "Prueba-Go/gen/examenes"
	"Prueba-Go/services/examenes/internal/handler"
	"Prueba-Go/services/examenes/internal/repository"
	"Prueba-Go/services/examenes/internal/service"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/jmoiron/sqlx"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"
)

func main() {
	// Log estructurado en JSON, igual que el gateway y auth.
	//
	// Railway indexa los logs JSON por campo: con texto plano no se puede
	// filtrar por user_id ni por error, y diagnosticar obliga a leer a ojo.
	// LOG_LEVEL=debug baja el umbral.
	nivel := slog.LevelInfo
	if getEnvOr("LOG_LEVEL", "") == "debug" {
		nivel = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: nivel})))

	db, err := sqlx.Connect("pgx", requireEnv("DATABASE_URL"))
	if err != nil {
		slog.Error("DB", "error", err)
		os.Exit(1)
	}
	defer db.Close()
	// Pool de conexiones.
	//
	// Sin esto, `database/sql` usa MaxIdleConns=2 y MaxOpenConns ilimitado, y
	// las dos mitades hacen daño:
	//
	//   · Con 2 inactivas, tras cada ráfaga el pool cierra el resto. La ráfaga
	//     siguiente abre conexiones TCP nuevas contra Postgres, y en la red de
	//     Railway eso son cientos de milisegundos. Medido en el panel de admin:
	//     el mismo endpoint daba 17 ms en una carga y 1,24 s en la siguiente,
	//     según a cuál le tocara pagar el establecimiento.
	//
	//   · Sin techo de conexiones abiertas, una ráfaga grande puede pedir más
	//     de las que acepta el servidor y empezar a fallar en vez de encolar.
	//
	// 25 abiertas y 10 inactivas: el techo protege a Postgres y las inactivas
	// hacen que una pantalla con cinco peticiones simultáneas no pague apertura.
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(10)
	// Las conexiones se renuevan: Railway corta las ociosas por su cuenta y una
	// conexión muerta en el pool se descubre al usarla, como un error suelto.
	db.SetConnMaxLifetime(30 * time.Minute)
	db.SetConnMaxIdleTime(5 * time.Minute)

	if err := runMigrations(db); err != nil {
		slog.Error("Migraciones fallidas", "error", err)
		os.Exit(1)
	}

	repo := repository.NewExamenesRepository(db)
	svc := service.NewExamenesService(repo)
	h := handler.NewExamenesHandler(svc)

	lis, _ := net.Listen("tcp", ":"+getEnvOr("GRPC_PORT", "50055"))
	srv := grpc.NewServer()
	examenespb.RegisterExamenesServiceServer(srv, h)
	reflection.Register(srv)

	slog.Info("examenes-service iniciado", "port", getEnvOr("GRPC_PORT", "50055"))
	if err := srv.Serve(lis); err != nil {
		slog.Error("Serve", "error", err)
		os.Exit(1)
	}
}

func requireEnv(k string) string {
	v := os.Getenv(k)
	if v == "" {
		slog.Error("variable requerida", "key", k)
		os.Exit(1)
	}
	return v
}

func getEnvOr(k, fb string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fb
}

func runMigrations(db *sqlx.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS examenes (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			title VARCHAR(200) NOT NULL,
			description TEXT DEFAULT '',
			instructor_id UUID,
			capacitacion_id UUID,
			deleted_at TIMESTAMPTZ,
			created_at TIMESTAMPTZ DEFAULT NOW()
		)`,
		`CREATE TABLE IF NOT EXISTS preguntas (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			examen_id UUID NOT NULL REFERENCES examenes(id) ON DELETE CASCADE,
			texto TEXT NOT NULL,
			tipo VARCHAR(30) NOT NULL DEFAULT 'multiple_choice',
			valor NUMERIC(5,2) NOT NULL DEFAULT 1,
			orden INT NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS opciones (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			pregunta_id UUID NOT NULL REFERENCES preguntas(id) ON DELETE CASCADE,
			texto TEXT NOT NULL,
			es_correcta BOOLEAN NOT NULL DEFAULT false
		)`,
		`CREATE TABLE IF NOT EXISTS respuestas_examen (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			examen_id UUID NOT NULL REFERENCES examenes(id) ON DELETE CASCADE,
			user_id UUID NOT NULL,
			user_name TEXT NOT NULL DEFAULT '',
			pregunta_id UUID NOT NULL REFERENCES preguntas(id) ON DELETE CASCADE,
			opcion_id UUID REFERENCES opciones(id) ON DELETE SET NULL,
			respuesta_texto TEXT,
			respondido_at TIMESTAMPTZ DEFAULT NOW(),
			UNIQUE(user_id, pregunta_id)
		)`,
		`CREATE TABLE IF NOT EXISTS asignaciones_examen (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			examen_id UUID NOT NULL REFERENCES examenes(id) ON DELETE CASCADE,
			user_id UUID NOT NULL,
			assigned_at TIMESTAMPTZ DEFAULT NOW(),
			UNIQUE(examen_id, user_id)
		)`,
		// Columnas que pueden faltar en BDs existentes
		`ALTER TABLE examenes ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ`,
		`ALTER TABLE respuestas_examen ADD COLUMN IF NOT EXISTS user_name TEXT NOT NULL DEFAULT ''`,

		// Porcentaje mínimo para aprobar, por examen. El 80 es el valor que estuvo
		// fijo en el código, así que los exámenes ya creados no cambian.
		`ALTER TABLE examenes ADD COLUMN IF NOT EXISTS calificacion_minima NUMERIC(5,2) NOT NULL DEFAULT 80`,

		// Historial de intentos. `respuestas_examen` solo guarda el último, así
		// que sin esta tabla se pierde cuántas veces se presentó y cómo evolucionó.
		// No hay historial de los intentos anteriores a esta migración.
		`CREATE TABLE IF NOT EXISTS intentos_examen (
			id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			examen_id   UUID NOT NULL REFERENCES examenes(id) ON DELETE CASCADE,
			user_id     UUID NOT NULL,
			user_name   TEXT NOT NULL DEFAULT '',
			numero      INT  NOT NULL,
			puntaje     NUMERIC(8,2) NOT NULL DEFAULT 0,
			puntaje_max NUMERIC(8,2) NOT NULL DEFAULT 0,
			porcentaje  NUMERIC(6,2) NOT NULL DEFAULT 0,
			minima      NUMERIC(5,2) NOT NULL DEFAULT 80,
			aprobado    BOOLEAN NOT NULL DEFAULT false,
			respuestas  JSONB NOT NULL DEFAULT '[]'::jsonb,
			created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			UNIQUE(examen_id, user_id, numero)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_intentos_examen_alumno ON intentos_examen(examen_id, user_id)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return fmt.Errorf("migración fallida: %w", err)
		}
	}
	slog.Info("examenes: migraciones aplicadas")
	return nil
}
