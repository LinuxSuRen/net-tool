<script setup>
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Refresh } from '@element-plus/icons-vue'
import { scanWifi, streamWifi, connectWifi, disconnectWifi, getInterfaces, getWifiRadio, setWifiRadio } from '../api'
import { usePersistentFilter, usePersistentSort, readPreference, writePreference } from '../preferences'
import { sortRows } from '../sorting'
import WifiPasswordDialog from '../components/WifiPasswordDialog.vue'

const props = defineProps({
  capabilities: { type: Object, default: null }
})

const networks = ref([])
const loading = ref(false)
const interfaces = ref([])
const scanDenied = ref(false)
const radioOn = ref(true)
const radioBusy = ref(false)
let wifiStream = null
const radioSupported = computed(() => !props.capabilities || props.capabilities.wifi_radio !== false)
const SHOW_CHANNELS_KEY = 'wifi.showSameSSIDChannels'
const showSameSSIDChannels = ref(readPreference(SHOW_CHANNELS_KEY, false))

const dialogVisible = ref(false)
const target = ref(null)
const password = ref('')
const remember = ref(false)
const attempts = ref(3)
const connecting = ref(false)
const disconnectingSSID = ref('')
const passwordDialogVisible = ref(false)
const passwordDialogSSID = ref('')

function openPasswordDialog(row) {
  passwordDialogSSID.value = row?.ssid || currentSSID.value || ''
  passwordDialogVisible.value = true
}

const { filter, resetFilter } = usePersistentFilter('wifi', {
  keyword: '',
  security: 'all',
  status: 'all'
})
const { sort, onSortChange, resetSort } = usePersistentSort('wifi')
const tableKey = ref(0)

function resetAll() {
  resetFilter()
  resetSort()
  tableKey.value++ // re-mount so Element Plus picks up the restored default-sort
}

// 记住密码只保存在当前浏览器，按 SSID 隔离；后端不接收该选项，也不落盘密码。
const REMEMBER_PREFIX = 'net-tool.wifi.password.'

function passwordKey(ssid) {
  return REMEMBER_PREFIX + encodeURIComponent(ssid)
}

function rememberedPassword(ssid) {
  try {
    return localStorage.getItem(passwordKey(ssid)) || ''
  } catch (e) {
    return ''
  }
}

function storePassword(ssid, pwd) {
  try {
    if (pwd) localStorage.setItem(passwordKey(ssid), pwd)
    else localStorage.removeItem(passwordKey(ssid))
  } catch (e) {
    // 隐私模式下 localStorage 可能不可用：不影响本次连接
  }
}

const scanSupported = computed(() => !props.capabilities || props.capabilities.wifi_scan !== false)

// 多网卡时由用户选择要扫描/连接的无线网卡，选择保存在浏览器。
const SELECTED_IFACE_KEY = 'wifi.interface'
const selectedInterface = ref(readPreference(SELECTED_IFACE_KEY, ''))
const wifiInterfaces = computed(() => interfaces.value.filter(item => item.type === 'wifi'))
const interfaceSelectSupported = computed(() =>
  !props.capabilities || props.capabilities.wifi_interface_select !== false
)
const showInterfaceSelect = computed(() =>
  interfaceSelectSupported.value && wifiInterfaces.value.length > 1
)
const selectedIface = computed(() =>
  wifiInterfaces.value.find(item => item.name === selectedInterface.value) || null
)
// 传给后端的网卡名：选中网卡不存在或尚未加载时留空，让后端使用默认网卡。
const selectedInterfaceName = computed(() => selectedIface.value?.name || '')
const displayWifiInterface = computed(() =>
  selectedInterfaceName.value || wifiInterfaces.value[0]?.name || ''
)
const currentSSID = computed(() => selectedIface.value?.ssid || '')

watch(selectedInterface, name => writePreference(SELECTED_IFACE_KEY, name || ''))
watch(showSameSSIDChannels, value => writePreference(SHOW_CHANNELS_KEY, !!value))

// 保持选中项有效：网卡被拔掉或首次加载时回退到一块已关联的网卡。
function ensureSelectedInterface() {
  const list = wifiInterfaces.value
  if (!list.length) {
    selectedInterface.value = ''
    return
  }
  if (list.some(item => item.name === selectedInterface.value)) return
  selectedInterface.value = (list.find(item => item.ssid) || list[0]).name
}

function interfaceLabel(iface) {
  return iface.ssid ? `${iface.name} · ${iface.ssid}` : `${iface.name} · 未连接`
}

async function handleInterfaceChange() {
  // 切换网卡后旧列表已不再属于当前网卡，立刻清空避免误点连接。
  networks.value = []
  closeWifiStream()
  await scan()
  openWifiStream()
}

function isCurrent(row) {
  return !!row.current || (!!currentSSID.value && row.ssid === currentSSID.value)
}

// 默认按 SSID 合并扫描结果，优先保留当前连接，其次保留信号最强的信道。
const visibleNetworks = computed(() => {
  if (showSameSSIDChannels.value) return networks.value

  const bySSID = new Map()
  networks.value.forEach((row, index) => {
    // 隐藏 SSID 没有可用的分组键，保留每条扫描记录。
    const key = row.ssid ? `ssid:${row.ssid}` : `hidden:${index}`
    const existing = bySSID.get(key)
    if (!existing ||
      (isCurrent(row) && !isCurrent(existing)) ||
      (!isCurrent(existing) && Number(row.signal || 0) > Number(existing.signal || 0))) {
      bySSID.set(key, row)
    }
  })
  return [...bySSID.values()]
})

// 安全性选项来自本次扫描结果，包含 WPA2/WPA3-Personal 等实际值
const securityOptions = computed(() =>
  [...new Set(visibleNetworks.value.map(row => row.security).filter(Boolean))].sort()
)

const filteredNetworks = computed(() => {
  const q = String(filter.keyword || '').trim().toLowerCase()
  return visibleNetworks.value.filter(row => {
    if (q) {
      const text = [row.ssid, row.security, row.channel]
        .filter(value => value !== undefined && value !== null)
        .join(' ').toLowerCase()
      if (!text.includes(q)) return false
    }
    if (filter.security === 'open') {
      if (row.security) return false
    } else if (filter.security !== 'all' && row.security !== filter.security) {
      return false
    }
    if (filter.status === 'current' && !isCurrent(row)) return false
    if (filter.status === 'other' && isCurrent(row)) return false
    return true
  })
})

const sortedNetworks = computed(() => sortRows(filteredNetworks.value, sort, (row, prop) => {
  switch (prop) {
    case 'signal': return Number(row.signal || 0)
    case 'channel': return Number(row.channel || 0)
    case 'current': return isCurrent(row) ? 1 : 0
    case 'security': return row.security || ''
    default: return row.ssid || ''
  }
}))

// 快速切换网卡时丢弃较早请求的结果，避免旧扫描覆盖新网卡。
let scanSeq = 0

async function scan() {
  if (!scanSupported.value) return
  const seq = ++scanSeq
  loading.value = true
  try {
    const data = await scanWifi(selectedInterfaceName.value || undefined)
    if (seq !== scanSeq) return
    networks.value = Array.isArray(data) ? data : []
    scanDenied.value = false
  } catch (e) {
    if (seq !== scanSeq) return
    if (e.code === 'permission_denied') {
      scanDenied.value = true
    } else if (e.code === 'wifi_radio_disabled') {
      // 无线开关是关的：这是一种状态而非错误，界面直接给出开关
      radioOn.value = false
      networks.value = []
      scanDenied.value = false
    } else {
      scanDenied.value = false
      ElMessage.error(e.message)
    }
  } finally {
    if (seq === scanSeq) loading.value = false
  }
}

function closeWifiStream() {
  wifiStream?.close()
  wifiStream = null
}

function openWifiStream() {
  closeWifiStream()
  if (!scanSupported.value || !radioOn.value) return
  wifiStream = streamWifi(selectedInterfaceName.value || undefined, {
    onData(data) {
      networks.value = data
      scanDenied.value = false
    },
    onError(error) {
      if (error?.code === 'permission_denied') scanDenied.value = true
    }
  })
}

async function loadRadio() {
  if (!radioSupported.value) return
  try {
    const data = await getWifiRadio()
    radioOn.value = !!data?.enabled
  } catch (e) {
    // 后端不支持 radio 查询时保持默认展示，不阻塞扫描
  }
}

async function handleRadioChange(value) {
  radioBusy.value = true
  try {
    await setWifiRadio(value)
    ElMessage.success(value ? 'Wi-Fi 已开启' : 'Wi-Fi 已关闭')
    if (value) {
      await scan()
      openWifiStream()
    } else {
      closeWifiStream()
      networks.value = []
    }
  } catch (e) {
    ElMessage.error(e.message)
    await loadRadio() // 开关回滚到真实状态
  } finally {
    radioBusy.value = false
  }
}

async function loadInterfaces() {
  try {
    const data = await getInterfaces()
    interfaces.value = Array.isArray(data) ? data : []
    ensureSelectedInterface()
  } catch (e) {
    // 网卡列表仅用于确定连接用的网卡名，失败时以空字符串提交
  }
}

function openConnect(row) {
  target.value = row
  const saved = rememberedPassword(row.ssid)
  password.value = saved
  remember.value = !!saved
  attempts.value = 3
  dialogVisible.value = true
}

async function refreshAfterChange() {
  await loadInterfaces()
  await scan()
}

async function handleConnect() {
  if (!target.value) return
  connecting.value = true
  try {
    await connectWifi({
      interface: selectedInterfaceName.value,
      ssid: target.value.ssid,
      password: password.value,
      attempts: attempts.value
    })
    storePassword(target.value.ssid, remember.value ? password.value : '')
    ElMessage.success('连接成功')
    dialogVisible.value = false
    await refreshAfterChange()
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    connecting.value = false
  }
}

async function handleDisconnect(row) {
  try {
    await ElMessageBox.confirm(`确定要断开 Wi-Fi「${row.ssid}」吗？`, '断开 Wi-Fi', {
      type: 'warning',
      confirmButtonText: '断开',
      cancelButtonText: '取消'
    })
  } catch (e) {
    return // 用户取消
  }
  disconnectingSSID.value = row.ssid
  try {
    await disconnectWifi(selectedInterfaceName.value)
    ElMessage.success('已断开 Wi-Fi')
    await refreshAfterChange()
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    disconnectingSSID.value = ''
  }
}

onMounted(async () => {
  // 先确定无线网卡，再按选中的网卡扫描，避免首屏扫到错误网卡。
  loadRadio()
  await loadInterfaces()
  await scan()
  openWifiStream()
})

onUnmounted(closeWifiStream)
</script>

<template>
  <section class="block">
    <div class="block__header">
      <div>
        <h2 class="block__title">Wi-Fi 网络</h2>
        <p class="block__desc">选择无线网卡，扫描附近的无线网络并连接</p>
      </div>
      <div class="block__actions">
        <el-switch
          v-if="radioSupported"
          v-model="radioOn"
          class="wifi-radio"
          :loading="radioBusy"
          active-text="Wi-Fi 开关"
          @change="handleRadioChange"
        />
        <el-switch
          v-model="showSameSSIDChannels"
          active-text="显示多信道"
          inactive-text="隐藏多信道"
        />
        <el-select
          v-if="showInterfaceSelect"
          v-model="selectedInterface"
          class="wifi-iface-select"
          @change="handleInterfaceChange"
        >
          <el-option
            v-for="iface in wifiInterfaces"
            :key="iface.name"
            :label="interfaceLabel(iface)"
            :value="iface.name"
          />
        </el-select>
        <span v-else-if="displayWifiInterface" class="mono wifi-iface">网卡 {{ displayWifiInterface }}</span>
        <el-button @click="openPasswordDialog(null)">找回密码</el-button>
        <el-button :icon="Refresh" :loading="loading" :disabled="!scanSupported" @click="scan">刷新</el-button>
      </div>
    </div>

    <el-alert
      v-if="radioSupported && !radioOn"
      type="warning"
      :closable="false"
      title="Wi-Fi 开关处于关闭状态"
      description="无线网卡被系统关闭时，扫描不到任何网络，连接也只会报「找不到网络」。请打开上方的 Wi-Fi 开关。"
    />

    <el-alert
      v-if="!scanSupported"
      type="warning"
      :closable="false"
      title="当前系统不支持 Wi-Fi 扫描"
    />

    <el-alert
      v-else-if="scanDenied"
      type="warning"
      :closable="false"
      title="Wi-Fi 扫描需要定位授权"
      description="服务端已尝试弹出系统定位授权窗口，请在弹窗中点击允许后重新扫描；若未出现弹窗，请在系统设置的隐私与安全性中为终端 App 开启定位服务后再试。"
    />

    <template v-else>
      <div class="filter-bar">
        <el-input
          v-model="filter.keyword"
          class="filter-bar__keyword"
          placeholder="按 SSID 或安全性过滤"
          clearable
        />
        <el-select v-model="filter.security" class="filter-bar__select">
          <el-option label="全部安全性" value="all" />
          <el-option label="开放" value="open" />
          <el-option v-for="sec in securityOptions" :key="sec" :label="sec" :value="sec" />
        </el-select>
        <el-select v-model="filter.status" class="filter-bar__select">
          <el-option label="全部状态" value="all" />
          <el-option label="当前连接" value="current" />
          <el-option label="其他网络" value="other" />
        </el-select>
        <span class="filter-bar__count">{{ filteredNetworks.length }} / {{ visibleNetworks.length }}</span>
        <el-button class="filter-bar__reset" link @click="resetAll">重置</el-button>
      </div>

      <el-table
        :key="tableKey"
        v-loading="loading"
        :data="sortedNetworks"
        :default-sort="sort"
        border
        empty-text="没有匹配的网络"
        @sort-change="onSortChange"
      >
        <el-table-column label="SSID" prop="ssid" min-width="160" sortable="custom">
          <template #default="{ row }">
            <span class="mono">{{ row.ssid }}</span>
          </template>
        </el-table-column>
        <el-table-column label="信号" prop="signal" min-width="170" sortable="custom">
          <template #default="{ row }">
            <div class="wifi-signal">
              <el-progress :percentage="row.signal || 0" :stroke-width="6" :show-text="false" class="wifi-signal__bar" />
              <span class="wifi-signal__num">{{ row.signal || 0 }}%</span>
            </div>
          </template>
        </el-table-column>
        <el-table-column label="安全性" prop="security" min-width="120" sortable="custom">
          <template #default="{ row }">
            <span v-if="row.security">{{ row.security }}</span>
            <span v-else class="text-dim">开放</span>
          </template>
        </el-table-column>
        <el-table-column label="信道" prop="channel" width="80" sortable="custom">
          <template #default="{ row }">
            <span class="mono">{{ row.channel || '—' }}</span>
          </template>
        </el-table-column>
        <el-table-column label="当前" prop="current" width="80" sortable="custom">
          <template #default="{ row }">
            <el-tag v-if="isCurrent(row)" type="success" size="small">当前</el-tag>
            <span v-else class="text-dim">—</span>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="130" fixed="right">
          <template #default="{ row }">
            <el-button
              v-if="isCurrent(row)"
              link
              type="danger"
              :loading="disconnectingSSID === row.ssid"
              @click="handleDisconnect(row)"
            >断开</el-button>
            <el-button v-else link type="primary" @click="openConnect(row)">连接</el-button>
            <el-button link type="warning" @click="openPasswordDialog(row)">找回</el-button>
          </template>
        </el-table-column>
      </el-table>
    </template>

    <el-dialog
      :model-value="dialogVisible"
      :title="`连接 ${target ? target.ssid : ''}`"
      width="440px"
      @update:model-value="value => (dialogVisible = value)"
    >
      <el-form label-width="70px" @submit.prevent>
        <el-form-item label="密码">
          <el-input
            v-model="password"
            type="password"
            show-password
            autocomplete="off"
            placeholder="开放网络无需填写密码"
          />
        </el-form-item>
        <el-form-item label="记住密码">
          <div class="wifi-options">
            <el-checkbox v-model="remember">记住密码</el-checkbox>
            <span class="text-dim">仅保存在当前浏览器</span>
          </div>
        </el-form-item>
        <el-form-item label="重试次数">
          <el-input-number v-model="attempts" :min="1" :max="5" size="small" />
          <span class="text-dim wifi-options__hint">失败后自动重新关联</span>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="connecting" @click="handleConnect">连接</el-button>
      </template>
    </el-dialog>

    <WifiPasswordDialog
      v-model="passwordDialogVisible"
      :ssid="passwordDialogSSID"
      :iface="selectedInterfaceName"
      :networks="networks"
      @done="refreshAfterChange"
    />
  </section>
</template>

<style scoped>
.wifi-iface {
  font-size: 13px;
  color: var(--color-text-dim);
}

.wifi-iface-select {
  width: 280px;
}

.wifi-options {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  flex-wrap: wrap;
}

.wifi-options__hint {
  margin-left: var(--space-2);
  font-size: 12px;
}

.wifi-signal {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.wifi-signal__bar {
  flex: 1;
  min-width: 80px;
}

.wifi-signal__num {
  width: 38px;
  text-align: right;
  color: var(--color-text-secondary);
  font-family: var(--font-mono);
  font-size: 13px;
}
</style>
