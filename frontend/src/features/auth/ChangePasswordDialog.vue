<!-- 头像菜单 › 修改密码：弹窗里改自己的密码。改完其它浏览器上的登录会被作废。 -->
<script setup lang="ts">
import type { Me } from '../../api/types'
import { t } from '../../shared/i18n'
import { meState } from '../../shared/me'
import { toast } from '../../shared/toast'
import Modal from '../../shared/ui/Modal.vue'
import PasswordForm from './PasswordForm.vue'

const emit = defineEmits<{ close: [] }>()

function changed(me: Me) {
  meState.me = me
  toast(t('密码已修改，其它浏览器上的登录已经退出'))
  emit('close')
}
</script>

<template>
  <Modal :title="t('修改密码')" width="400px" @close="emit('close')">
    <PasswordForm :username="meState.me?.name ?? ''" @changed="changed" />
  </Modal>
</template>
