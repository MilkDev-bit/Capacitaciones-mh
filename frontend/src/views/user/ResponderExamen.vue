<script setup lang="ts">
import { ref, computed, onMounted } from 'vue'
import { useRoute } from 'vue-router'
import api from '../../api'
import iziToast from 'izitoast'
import { useDC3Store } from '../../stores/dc3'

const route = useRoute()
const dc3 = useDC3Store()
const examen = ref<any>(null)
const respuestas = ref<Record<string, string>>({})
const resultado = ref<any>(null)
const loading = ref(false)
const submitted = ref(false)

onMounted(async () => {
  const res = await api.get(`/examenes/${route.params.id}`)
  examen.value = res.data
  if (res.data.ya_respondido) {
    resultado.value = {
      porcentaje: res.data.porcentaje ?? 0,
      puntaje: res.data.puntaje ?? 0,
      puntaje_max: res.data.puntaje_max ?? 0,
      calificacion_minima: res.data.calificacion_minima,
      ya_respondido: true,
    }
    submitted.value = true
  }
})

async function enviar() {
  const preguntas = examen.value?.preguntas || []
  const sinResponder = preguntas.filter((p: any) => !respuestas.value[p.id])
  if (sinResponder.length > 0) {
    iziToast.warning({ title: 'Aviso', message: `Tienes ${sinResponder.length} pregunta(s) sin responder.` })
    return
  }
  loading.value = true
  try {
    const payload = preguntas.map((p: any) => ({
      pregunta_id: String(p.id),
      opcion_id: p.tipo !== 'open_text' ? String(respuestas.value[p.id]) : '',
      respuesta_texto: p.tipo === 'open_text' ? String(respuestas.value[p.id] || '') : '',
    }))
    const res = await api.post(`/examenes/${route.params.id}/submit`, payload)
    resultado.value = res.data
    submitted.value = true
  } finally {
    loading.value = false
  }
}

// Porcentaje que hay que sacar para aprobar. Lo fija el instructor por examen
// (80 si no dice nada) y viaja con el examen y con el resultado; antes el 80 estaba
// escrito en seis sitios de esta pantalla.
const minima = computed(() =>
  Number(resultado.value?.calificacion_minima ?? examen.value?.calificacion_minima) || 80)

// El servidor es quien decide: el campo `aprobado` solo llega cuando es true
// (los campos en falso no se serializan), así que su ausencia se resuelve
// comparando con la misma mínima.
const aprobado = computed(() => {
  if (!resultado.value) return false
  if (resultado.value.aprobado === true) return true
  return resultado.value.porcentaje >= minima.value
})

function getColor(pct: number) {
  if (pct >= minima.value) return '#10b981'
  if (pct >= minima.value - 10) return '#f59e0b'
  return '#ef4444'
}

function reintentar() {
  submitted.value = false
  resultado.value = null
  respuestas.value = {}
  window.scrollTo({ top: 0, behavior: 'smooth' })
}

/**
 * La constancia es de la capacitación, no del examen.
 *
 * El título del examen se limpia solo para la cabecera del modal; los datos
 * reales los resuelve el backend a partir de `capacitacion_id`. La versión
 * anterior mandaba ese título recortado al formulario externo como nombre del
 * curso, así que la constancia podía salir con "Final" pegado al nombre.
 */
function tramitarDC3() {
  let nombreCurso = examen.value?.title || 'Capacitación'
  nombreCurso = nombreCurso.replace(/^Exám?en(\s+Final)?\s*[-–:]*\s*/i, '').trim() || nombreCurso
  dc3.abrir(examen.value?.capacitacion_id, nombreCurso)
}
</script>

<template>
  <div>
    <router-link to="/usuario/examenes" class="back-link">
      <svg width="16" height="16" fill="none" stroke="currentColor" stroke-width="2.5" viewBox="0 0 24 24"><path d="M19 12H5M12 5l-7 7 7 7"/></svg>
      Volver a exámenes
    </router-link>

    <!-- Examen activo -->
    <div v-if="!submitted">
      <div v-if="examen" class="exam-wrap">
        <!-- Header -->
        <div class="exam-header-card">
          <div class="exam-type-bar"></div>
          <div class="exam-header-body">
            <span class="exam-badge">Exámen</span>
            <h2>{{ examen.title }}</h2>
            <p v-if="examen.description">{{ examen.description }}</p>
            <div class="exam-stats">
            <span>📌 {{ examen.preguntas?.length || 0 }} preguntas</span>
              <span>•</span>
              <span>{{ examen.preguntas?.reduce((s: number, p: any) => s + (p.valor || 1), 0) }} puntos en total</span>
              <span>•</span>
              <span>✅ Aprueba con {{ minima }}%</span>
            </div>
          </div>
        </div>

        <!-- Preguntas -->
        <div
          v-for="(p, i) in examen.preguntas" :key="p.id"
          class="question-card"
          :class="{ answered: !!respuestas[p.id] }"
        >
          <div class="q-header">
            <span class="q-num">{{ (i as number) + 1 }}</span>
            <span class="q-text">{{ p.texto }}</span>
            <span class="q-pts">{{ p.valor }} pt{{ p.valor !== 1 ? 's' : '' }}</span>
          </div>
          <div class="q-options">
            <label
              v-for="o in p.opciones" :key="o.id"
              :class="['option', { selected: respuestas[p.id] === o.id }]"
            >
              <input type="radio" :name="p.id" :value="o.id" v-model="respuestas[p.id]" hidden />
              <span class="option-radio"></span>
              <span>{{ o.texto }}</span>
            </label>
          </div>
        </div>

        <button class="btn btn-primary submit-btn" :disabled="loading" @click="enviar">
          <span v-if="loading" class="spinner" style="width:18px;height:18px"></span>
          <span>{{ loading ? 'Enviando…' : 'Enviar exámen' }}</span>
        </button>
      </div>
      <div v-else class="loading">
        <div class="spinner"></div>
        <p>Cargando exámen…</p>
      </div>
    </div>

    <!-- Resultado -->
    <div v-else class="result-card">
      <div class="result-icon">
        <svg v-if="aprobado" width="56" height="56" fill="none" stroke="#22c55e" stroke-width="1.5" viewBox="0 0 24 24"><path d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z"/></svg>
        <svg v-else width="56" height="56" fill="none" stroke="#f97316" stroke-width="1.5" viewBox="0 0 24 24"><path d="M12 6.253v13m0-13C10.832 5.477 9.246 5 7.5 5S4.168 5.477 3 6.253v13C4.168 18.477 5.754 18 7.5 18s3.332.477 4.5 1.253m0-13C13.168 5.477 14.754 5 16.5 5c1.747 0 3.332.477 4.5 1.253v13C19.832 18.477 18.247 18 16.5 18c-1.746 0-3.332.477-4.5 1.253"/></svg>
      </div>
      <h2>{{ (resultado.ya_respondido && aprobado) ? 'Ya completaste y aprobaste este exámen' : 'Exámen completado' }}</h2>
      <div class="score-ring" :style="{ '--pct': resultado.porcentaje, '--color': getColor(resultado.porcentaje) }">
        <svg viewBox="0 0 100 100" class="ring-svg">
          <circle cx="50" cy="50" r="44" fill="none" stroke="var(--border)" stroke-width="8"/>
          <circle
            cx="50" cy="50" r="44" fill="none"
            :stroke="getColor(resultado.porcentaje)" stroke-width="8"
            stroke-linecap="round"
            :stroke-dasharray="`${2 * Math.PI * 44}`"
            :stroke-dashoffset="`${2 * Math.PI * 44 * (1 - resultado.porcentaje / 100)}`"
            transform="rotate(-90 50 50)"
          />
        </svg>
        <span class="ring-pct" :style="{ color: getColor(resultado.porcentaje) }">{{ resultado.porcentaje.toFixed(0) }}%</span>
      </div>
      <p class="result-detail">
        Obtuviste <strong>{{ resultado.puntaje }}</strong> de <strong>{{ resultado.puntaje_max }}</strong> puntos
      </p>
      <p class="result-verdict" :style="{ color: getColor(resultado.porcentaje) }">
        {{ aprobado ? '¡Aprobado! Excelente trabajo.' : `No aprobado — necesitas al menos ${minima}% para aprobar` }}
      </p>
      <div style="display: flex; gap: 12px; justify-content: center; margin-top: 10px; flex-wrap: wrap;">
        <router-link to="/usuario/examenes" class="btn btn-secondary" style="display:inline-flex">Volver a mis exámenes</router-link>
        <button v-if="!aprobado" @click="reintentar" class="btn btn-primary" style="display:inline-flex">🔄 Reintentar Examen</button>
        <!-- Sin capacitación asociada no hay constancia que emitir: el botón
             abriría un modal vacío, así que ni se pinta. -->
        <button v-if="aprobado && examen?.capacitacion_id" @click="tramitarDC3" class="btn btn-primary" style="display:inline-flex; background: #10b981; border-color: #10b981;">📋 Tramitar Constancia DC-3</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.back-link {
  display: inline-flex; align-items: center; gap: 6px;
  color: var(--muted); font-size: 0.87rem; font-weight: 600;
  margin-bottom: 24px; transition: color 0.15s;
}
.back-link:hover { color: var(--brand); }

.exam-wrap { max-width: 720px; display: flex; flex-direction: column; gap: 16px; }

.exam-header-card { background: var(--surface); border-radius: var(--r-lg); overflow: hidden; box-shadow: var(--shadow-sm); }
.exam-type-bar { height: 5px; background: linear-gradient(90deg, #f97316, #dc2626); }
.exam-header-body { padding: 20px 24px; }
.exam-badge { font-size: 0.75rem; font-weight: 700; text-transform: uppercase; letter-spacing: .06em; color: var(--brand-dark); background: var(--brand-light); padding: 3px 10px; border-radius: 4px; display: inline-block; }
.exam-header-body h2 { font-size: 1.3rem; font-weight: 800; color: var(--dark); margin: 10px 0 6px; }
.exam-header-body p { color: var(--muted); font-size: 0.9rem; }
.exam-stats { display: flex; gap: 10px; align-items: center; margin-top: 10px; font-size: 0.82rem; color: var(--muted); font-weight: 600; }

.question-card {
  background: var(--surface); border-radius: var(--r-lg); padding: 20px 24px;
  box-shadow: var(--shadow-sm); border-left: 4px solid var(--border); transition: border-color 0.2s;
}
.question-card.answered { border-left-color: var(--brand); }
.q-header { display: flex; align-items: flex-start; gap: 12px; margin-bottom: 14px; }
.q-num {
  background: var(--brand-light); color: var(--brand-dark); font-weight: 800; font-size: 0.78rem;
  padding: 3px 9px; border-radius: 20px; white-space: nowrap; flex-shrink: 0;
}
.q-text { flex: 1; font-weight: 600; color: var(--dark); line-height: 1.5; }
.q-pts { font-size: 0.78rem; color: var(--success); font-weight: 700; white-space: nowrap; flex-shrink: 0; }
.q-options { display: flex; flex-direction: column; gap: 8px; }
.option {
  display: flex; align-items: center; gap: 12px;
  padding: 11px 15px; border: 2px solid var(--border); border-radius: var(--r);
  cursor: pointer; font-size: 0.9rem; color: var(--text); transition: all 0.15s;
}
.option:hover { border-color: var(--brand-border); background: var(--brand-light); }
.option.selected { border-color: var(--brand); background: var(--brand-light); color: var(--dark); font-weight: 600; }
.option-radio {
  width: 18px; height: 18px; border-radius: 50%; border: 2px solid var(--border);
  flex-shrink: 0; transition: all 0.15s; display: flex; align-items: center; justify-content: center;
}
.option.selected .option-radio { border-color: var(--brand); background: var(--brand); }
.option.selected .option-radio::after { content: ''; width: 6px; height: 6px; background: #fff; border-radius: 50%; }

.submit-btn { width: 100%; justify-content: center; gap: 8px; padding: 14px; font-size: 1rem; margin-top: 8px; }

.loading { display: flex; flex-direction: column; align-items: center; gap: 16px; padding: 60px; color: var(--muted); }

/* Resultado */
.result-card {
  background: var(--surface); border-radius: var(--r-xl); padding: 48px 32px;
  text-align: center; box-shadow: var(--shadow-lg); max-width: 480px;
  display: flex; flex-direction: column; align-items: center; gap: 14px;
}
.result-icon { display: flex; align-items: center; justify-content: center; }
.result-card h2 { font-size: 1.5rem; font-weight: 800; color: var(--dark); }
.score-ring { position: relative; width: 130px; height: 130px; margin: 8px auto; }
.ring-svg { width: 100%; height: 100%; }
.ring-pct { position: absolute; inset: 0; display: flex; align-items: center; justify-content: center; font-size: 1.6rem; font-weight: 800; }
.result-detail { color: var(--muted); font-size: 1rem; }
.result-verdict { font-size: 1.1rem; font-weight: 700; }

@media (max-width: 639px) { .result-card { padding: 32px 20px; } }
</style>
