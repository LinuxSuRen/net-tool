<script setup>
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Refresh } from '@element-plus/icons-vue'
import { addRoute, deleteRoute, getInterfaces, getRoutes } from '../api'

const props = defineProps({
  capabilities: { type: Object, default: null }
})

const SOURCE_TEXT = {
  static: '静态',
  default: '默认',
  connected: '直连',
  dhcp: 'DHCP',
  kernel: '内核',
  boot: '启动'
}

const INTERFACE_TYPE_TEXT = {
  ethernet: '有线',
  wifi: '无线',
  other: '其他'
}

const list = ref([])
const loading = ref(false)
const dialogVisible = ref(false)
const saving = ref(false)
const formRef = ref(null)
const interfaces = ref([])
const interfacesLoading = ref(false)
const interfacesError = ref('')
const addError = ref(null)
const pageError = ref(null)

const form = reactive({
  destination: '',
  gateway: '',
  interface: '',
  metric: 0,
  persist: false
})

const supported = computed(() => !props.capabilities || props.capabilities.routes !== false)
const persistSupported = computed(() => !props.capabilities || props.capabilities.route_persist !== false)
const interfaceOptions = computed(() => interfaces.value
  .filter(iface => iface && iface.name && iface.type !== 'loopback')
  .map(iface => {
    const details = []
    const kind = INTERFACE_TYPE_TEXT[iface.type]
    if (kind) details.push(kind)
    const ipv4 = Array.isArray(iface.ips) ? iface.ips.find(ip => ip.family === 'ipv4') : null
    if (ipv4 && ipv4.address) details.push(ipv4.address)
    if (!iface.up) details.push('未启用')
    return {
      name: iface.name,
      label: details.length ? `${iface.name}（${details.join(' · ')}）` : iface.name,
      up: !!iface.up,
      hasIPv4: !!ipv4,
      kind: iface.type
    }
  })
  .sort((a, b) => {
    const rank = iface => (iface.up ? 0 : 2) + (iface.hasIPv4 ? 0 : 1) +
      (iface.kind === 'wifi' ? 0 : iface.kind === 'ethernet' ? 1 : 2)
    return rank(a) - rank(b) || a.name.localeCompare(b.name)
  }))
const interfaceHint = computed(() => {
  if (interfacesLoading.value) return '正在加载网卡列表…'
  if (interfacesError.value) return '网卡列表加载失败，可留空由系统选择'
  return '不指定时由系统根据网关选择出口网卡'
})

function isIPv4(value) {
  const parts = String(value || '').trim().split('.')
  return parts.length === 4 && parts.every(p => /^\d+$/.test(p) && +p >= 0 && +p <= 255)
}

function validateDestination(rule, value, callback) {
  const text = String(value || '').trim()
  if (!text) return callback(new Error('请输入目标网段'))
  if (text === 'default') return callback()
  const [ip, prefix] = text.split('/')
  if (!isIPv4(ip)) return callback(new Error('请输入 IPv4 网段，例如 192.168.122.0/24'))
  if (prefix !== undefined && (!/^\d+$/.test(prefix) || +prefix < 1 || +prefix > 32)) {
    return callback(new Error('前缀长度范围 1 到 32'))
  }
  callback()
}

function validateGateway(rule, value, callback) {
  const text = String(value || '').trim()
  if (!text) return callback(new Error('请输入网关地址'))
  if (!isIPv4(text)) return callback(new Error('网关格式不正确'))
  if (text === '0.0.0.0') return callback(new Error('网关不能是 0.0.0.0'))
  callback()
}

const rules = {
  destination: [{ validator: validateDestination, trigger: 'blur' }],
  gateway: [{ validator: validateGateway, trigger: 'blur' }]
}

async function load() {
  loading.value = true
  try {
    const data = await getRoutes()
    list.value = Array.isArray(data) ? data : []
    pageError.value = null
  } catch (e) {
    pageError.value = {
      title: '加载路由失败',
      detail: `${e.message}。错误码：${e.code || 'unknown'}`
    }
  } finally {
    loading.value = false
  }
}

async function loadInterfaces() {
  interfacesLoading.value = true
  interfacesError.value = ''
  try {
    const data = await getInterfaces()
    interfaces.value = Array.isArray(data) ? data : []
  } catch (e) {
    interfaces.value = []
    interfacesError.value = e.message
  } finally {
    interfacesLoading.value = false
  }
}

function routeErrorDetail(e, action) {
  const code = (e && e.code) || 'unknown'
  if (code === 'permission_denied') {
    return {
      title: `${action}失败：权限不足`,
      detail: `修改系统路由表需要 root/管理员权限。请以管理员权限运行 net-tool 服务后重试（Linux 可使用 sudo）。错误码：${code}`
    }
  }
  if (code === 'command_failed') {
    return {
      title: `${action}失败：系统拒绝了路由变更`,
      detail: `请检查目标网段、网关和网卡选择是否正确，以及网关是否可达。技术细节已写入服务端日志。错误码：${code}`
    }
  }
  if (code === 'invalid_argument') {
    return {
      title: `${action}失败：填写内容有误`,
      detail: `${(e && e.message) || '请检查目标网段、网关和网卡。'}错误码：${code}`
    }
  }
  return {
    title: `${action}失败`,
    detail: `${(e && e.message) || '请稍后重试'}。错误码：${code}`
  }
}

function openAdd() {
  form.destination = ''
  form.gateway = ''
  form.interface = ''
  form.metric = 0
  form.persist = false
  addError.value = null
  dialogVisible.value = true
  loadInterfaces()
}

async function handleSave() {
  try {
    await formRef.value.validate()
  } catch (e) {
    return
  }
  saving.value = true
  addError.value = null
  try {
    await addRoute({
      destination: form.destination.trim(),
      gateway: form.gateway.trim(),
      interface: (form.interface || '').trim(),
      metric: Number(form.metric) || 0,
      persist: persistSupported.value ? form.persist : false
    })
    ElMessage.success('路由已添加')
    dialogVisible.value = false
    await load()
  } catch (e) {
    addError.value = routeErrorDetail(e, '添加')
  } finally {
    saving.value = false
  }
}

async function handleDelete(row) {
  const label = row.gateway ? `${row.destination} via ${row.gateway}` : row.destination
  try {
    await ElMessageBox.confirm(`确定删除路由 ${label}？`, '删除路由', {
      type: 'warning',
      confirmButtonText: '删除',
      cancelButtonText: '取消'
    })
  } catch (e) {
    return
  }
  try {
    await deleteRoute({
      destination: row.destination,
      gateway: row.gateway,
      persist: row.persist
    })
    ElMessage.success('路由已删除')
    pageError.value = null
    await load()
  } catch (e) {
    pageError.value = routeErrorDetail(e, '删除')
  }
}

function sourceText(row) {
  return SOURCE_TEXT[row.source] || row.source || '静态'
}

onMounted(load)
</script>

<template>
  <section class="block">
    <div class="block__header">
      <div>
        <h2 class="block__title">路由表</h2>
        <p class="block__desc">让访问特定网段的流量走指定网关，不改变默认路由</p>
      </div>
      <div class="block__actions">
        <el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
        <el-button type="primary" :disabled="!supported" @click="openAdd">添加路由</el-button>
      </div>
    </div>

    <el-alert
      v-if="!supported"
      type="warning"
      :closable="false"
      title="当前系统不支持查看或管理路由"
      class="routes-alert"
    />

    <el-alert
      v-if="pageError"
      type="error"
      show-icon
      :title="pageError.title"
      :description="pageError.detail"
      class="routes-error"
      @close="pageError = null"
    />

    <el-table
      v-loading="loading"
      :data="list"
      class="routes-table"
      row-key="destination"
      empty-text="暂无路由"
    >
      <el-table-column label="目标网段" prop="destination" min-width="150" />
      <el-table-column label="网关" prop="gateway" min-width="130">
        <template #default="{ row }">{{ row.gateway || '—' }}</template>
      </el-table-column>
      <el-table-column label="网卡" prop="interface" min-width="110">
        <template #default="{ row }">{{ row.interface || '—' }}</template>
      </el-table-column>
      <el-table-column label="跃点" prop="metric" width="80" />
      <el-table-column label="来源" width="90">
        <template #default="{ row }">
          <el-tag size="small" :type="row.source === 'default' ? 'warning' : 'info'">
            {{ sourceText(row) }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column label="持久" width="80">
        <template #default="{ row }">{{ row.persist ? '是' : '否' }}</template>
      </el-table-column>
      <el-table-column label="操作" width="100" fixed="right">
        <template #default="{ row }">
          <el-button link type="danger" :disabled="!supported || row.source === 'default' || row.source === 'connected'" @click="handleDelete(row)">删除</el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-dialog v-model="dialogVisible" title="添加路由" width="520px" :close-on-click-modal="false">
      <el-alert
        v-if="addError"
        type="error"
        show-icon
        :title="addError.title"
        :description="addError.detail"
        class="routes-error"
        @close="addError = null"
      />
      <el-form ref="formRef" :model="form" :rules="rules" label-width="96px">
        <el-form-item label="目标网段" prop="destination">
          <el-input v-model="form.destination" placeholder="例如 192.168.122.0/24" />
        </el-form-item>
        <el-form-item label="网关" prop="gateway">
          <el-input v-model="form.gateway" placeholder="例如 192.168.110.11" />
        </el-form-item>
        <el-form-item label="网卡">
          <div class="routes-field">
            <el-select
              v-model="form.interface"
              :loading="interfacesLoading"
              clearable
              filterable
              placeholder="不指定，由系统选择"
              no-data-text="暂无可选网卡"
              style="width: 100%"
            >
              <el-option label="不指定（由系统选择）" value="" />
              <el-option
                v-for="iface in interfaceOptions"
                :key="iface.name"
                :label="iface.label"
                :value="iface.name"
              />
            </el-select>
            <span class="routes-hint">{{ interfaceHint }}</span>
          </div>
        </el-form-item>
        <el-form-item label="跃点">
          <el-input-number v-model="form.metric" :min="0" :max="9999" controls-position="right" />
        </el-form-item>
        <el-form-item v-if="persistSupported" label="持久化">
          <el-switch v-model="form.persist" />
          <span class="routes-hint">写入 net-tool 路由文件，重启后由服务启动时自动恢复</span>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="handleSave">保存</el-button>
      </template>
    </el-dialog>
  </section>
</template>

<style scoped>
.routes-alert {
  margin-bottom: var(--space-3);
}

.routes-error {
  margin-bottom: var(--space-3);
}

.routes-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  width: 100%;
}

.routes-hint {
  margin-left: var(--space-2);
  color: var(--color-text-secondary, #909399);
  font-size: 12px;
}

.routes-field .routes-hint {
  margin-left: 0;
}
</style>
