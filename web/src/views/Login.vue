<script setup lang="ts">
import { ElMessage } from 'element-plus'
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { api, sessionEnded } from '@/api/client'

const router = useRouter()
const { t } = useI18n()
const password = ref('')
const loading = ref(false)

async function submit() {
  if (!password.value || loading.value) return
  loading.value = true
  try {
    await api.login(password.value)
    router.push('/')
  } catch (e) {
    ElMessage.error(`${t('login.failed')}: ${(e as Error).message}`)
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="vb-login">
    <el-card class="vb-login-card">
      <h2 style="margin-top: 0">{{ t('login.title') }}</h2>
      <el-alert
        v-if="sessionEnded"
        type="warning"
        :closable="false"
        :title="t('login.sessionEnded')"
        class="vb-login__ended"
      />
      <el-form @submit.prevent="submit">
        <el-form-item>
          <el-input
            v-model="password"
            type="password"
            :placeholder="t('login.password')"
            show-password
          />
        </el-form-item>
        <!-- One way in for the button and for Enter: the form's own submit. -->
        <el-button type="primary" native-type="submit" :loading="loading" style="width: 100%">
          {{ t('login.signIn') }}
        </el-button>
      </el-form>
    </el-card>
  </div>
</template>

<style scoped>
.vb-login {
  display: flex;
  justify-content: center;
  align-items: center;
  height: 70vh;
}
.vb-login-card {
  width: 320px;
}
.vb-login__ended {
  margin-bottom: 16px;
}
</style>
