package handler

import (
	"testing"

	cursospb "Prueba-Go/gen/cursos"
	leccionespb "Prueba-Go/gen/lecciones"
)

func TestRolDeCursos(t *testing.T) {
	cursos := []*cursospb.CursoResponse{
		{Id: "propio", InstructorId: "yo"},
		{Id: "asignado", InstructorId: "otro"},
	}

	casos := []struct {
		nombre          string
		userID, cursoID string
		cursos          []*cursospb.CursoResponse
		esperado        rolEnCurso
	}{
		{"dueño de su curso", "yo", "propio", cursos, dueno},
		{"revisor de un curso ajeno asignado", "yo", "asignado", cursos, revisor},
		{"curso que no está en su lista", "yo", "ajeno", cursos, sinAcceso},
		{"lista vacía", "yo", "propio", nil, sinAcceso},
		{"usuario vacío nunca tiene acceso", "", "propio", cursos, sinAcceso},
		{"curso vacío nunca tiene acceso", "yo", "", cursos, sinAcceso},
		// Un curso sin dueño registrado no debe convertir en dueño a quien tenga
		// el id de usuario vacío: el caso anterior lo cubre, y este asegura que
		// tampoco lo haga quien sí tiene id.
		{"curso sin dueño", "yo", "huerfano", []*cursospb.CursoResponse{{Id: "huerfano"}}, revisor},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			if got := rolDeCursos(c.userID, c.cursoID, c.cursos); got != c.esperado {
				t.Fatalf("rolDeCursos(%q, %q) = %d, se esperaba %d", c.userID, c.cursoID, got, c.esperado)
			}
		})
	}
}

// El orden de los niveles importa: exigirRol compara con `<`. Si alguien
// reordena las constantes, el revisor pasaría a poder editar.
func TestOrdenDeRoles(t *testing.T) {
	if !(sinAcceso < revisor && revisor < dueno) {
		t.Fatal("los roles deben ordenarse sinAcceso < revisor < dueno")
	}
}

func arbolDePrueba() *leccionespb.CursoTreeResponse {
	return &leccionespb.CursoTreeResponse{
		CursoId: "c1",
		Lecciones: []*leccionespb.LeccionResponse{
			{Id: "suelta"},
		},
		Modulos: []*leccionespb.ModuloResponse{
			{
				Id:        "m1",
				Lecciones: []*leccionespb.LeccionResponse{{Id: "l-en-modulo"}},
				Submodulos: []*leccionespb.SubmoduloResponse{
					{
						Id:        "s1",
						Lecciones: []*leccionespb.LeccionResponse{{Id: "l-en-sub"}},
					},
				},
			},
		},
	}
}

func TestIdsDelArbol(t *testing.T) {
	ids := idsDelArbol(arbolDePrueba())

	for _, id := range []string{"suelta", "l-en-modulo", "l-en-sub"} {
		if !ids.lecciones[id] {
			t.Errorf("la lección %q debería estar en el árbol", id)
		}
	}
	if !ids.modulos["m1"] || !ids.submodulos["s1"] {
		t.Error("faltan el módulo m1 o el submódulo s1")
	}
}

func TestIdsDelArbolNilNoPanic(t *testing.T) {
	ids := idsDelArbol(nil)
	if ids.contiene("m1", "", "") {
		t.Fatal("un árbol vacío no contiene nada")
	}
}

func TestContiene(t *testing.T) {
	ids := idsDelArbol(arbolDePrueba())

	casos := []struct {
		nombre                     string
		modulo, submodulo, leccion string
		esperado                   bool
	}{
		{"todo vacío (nada que comprobar)", "", "", "", true},
		{"módulo propio", "m1", "", "", true},
		{"módulo de otro curso", "m-ajeno", "", "", false},
		{"submódulo propio", "", "s1", "", true},
		{"submódulo de otro curso", "", "s-ajeno", "", false},
		{"lección suelta propia", "", "", "suelta", true},
		{"lección anidada propia", "", "", "l-en-sub", true},
		{"lección de otro curso", "", "", "l-ajena", false},
		// Un solo id ajeno entre varios propios basta para rechazar.
		{"módulo propio con lección ajena", "m1", "", "l-ajena", false},
		{"módulo ajeno con lección propia", "m-ajeno", "", "suelta", false},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			if got := ids.contiene(c.modulo, c.submodulo, c.leccion); got != c.esperado {
				t.Fatalf("contiene(%q, %q, %q) = %v, se esperaba %v",
					c.modulo, c.submodulo, c.leccion, got, c.esperado)
			}
		})
	}
}
