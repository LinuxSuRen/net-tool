<script setup>
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Refresh } from '@element-plus/icons-vue'
import { addRoute, deleteRoute, getRoutes } from '../api'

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

const list = ref([])
const loading = ref(false)
const dialogVisible = ref(false)
const saving = ref(false)
const formRef = ref(null)

const form = reactive({
  destination: '',
  gateway: '',
  interface: '',
  metric: 0,
  persist: false
})

const supported = computed(() => !props.capabilities || props.capabilities.routes !== false)
const persistSupported = computed(() => !props.capabilities || props.capabilities.route_persist !== false)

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
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    loading.value = false
  }
}

function openAdd() {
  form.destination = ''
  form.gateway = ''
  form.interface = ''
  form.metric = 0
  form.persist = false
  dialogVisible.value = true
}

async function handleSave() {
  try {
    await formRef.value.validate()
  } catch (e) {
    return
  }
  saving.value = true
  try {
    await addRoute({
      destination: form.destination.trim(),
      gateway: form.gateway.trim(),
      interface: form.interface.trim(),
      metric: Number(form.metric) || 0,
      persist: persistSupported.value ? form.persist : false
    })
    ElMessage.success('路由已添加')
    dialogVisible.value = false
    await load()
  } catch (e) {
    ElMessage.error(e.message)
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
    await load()
  } catch (e) {
    ElMessage.error(e.message)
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
      <el-form ref="formRef" :model="form" :rules="rules" label-width="96px">
        <el-form-item label="目标网段" prop="destination">
          <el-input v-model="form.destination" placeholder="例如 192.168.122.0/24" />
        </el-form-item>
        <el-form-item label="网关" prop="gateway">
          <el-input v-model="form.gateway" placeholder="例如 192.168.110.11" />
        </el-form-item>
        <el-form-item label="网卡">
          <el-input v-model="form.interface" placeholder="可选，例如 wlan0 或 Wi-Fi" />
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

.routes-hint {
  margin-left: var(--space-2);
  color: var(--color-text-secondary, #909399);
  font-size: 12px;
}
</style>
