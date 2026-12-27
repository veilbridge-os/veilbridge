import { ref } from 'vue'
import { emptyReview, stageRecorder } from '@/lib/draftReview'

// Shared by the request client and the live stream in this tab only.
export const review = ref(emptyReview())
export const receipts = stageRecorder(review)
