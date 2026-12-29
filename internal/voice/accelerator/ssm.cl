// Process exactly the two hops from one audio frame. A float2 holds the
// earlier and later hop of one neuron, sharing every matrix load. Only the
// recurrent step needs to consume hop 0 before computing hop 1.
inline float2 pair_linear(__global const float *matrix, __local const float2 *x,
                          int inputs, int outputs, int neuron) {
    float2 sum = (float2)(matrix[inputs * outputs + neuron]);
    #pragma unroll 32
    for (int i = 0; i < inputs; i++)
        sum = fma(x[i], (float2)(matrix[i * outputs + neuron]), sum);
    return sum;
}

__kernel void ssm(__global const float *model,
                  __global float *result) {
    __global const float *d = model + (768 + 1) * 1024;
    __global const float *c = d + 1024;
    __global const float *second = c + 1024;
    __global const float *third = second + (1024 + 1) * 1024;
    __global const float *head = third + (1024 + 1) * 1024;
    // Matches the transfer layout in SSMDevice.
    __global float *state = result + 2 * 128;
    __global const float *film = state + 1024;
    __global const float *input = film + 2048;
    __local float2 a[1024], b[1024];
    int lane = get_local_id(0), stride = get_local_size(0);

    for (int i = lane; i < 768; i += stride)
        a[i] = (float2)(input[i], input[768 + i]);
    barrier(CLK_LOCAL_MEM_FENCE);

    for (int i = lane; i < 1024; i += stride) {
        float2 z = fmax(pair_linear(model, a, 768, 1024, i), 0.0f);
        float decay = d[i];
        float s0 = decay * state[i] + (1.0f - decay) * z.x;
        float s1 = decay * s0 + (1.0f - decay) * z.y;
        state[i] = s1;
        float2 v = z + c[i] * (float2)(s0, s1);
        b[i] = fmax(v * (1.0f + film[i]) + film[1024 + i], 0.0f);
    }
    barrier(CLK_LOCAL_MEM_FENCE);

    for (int i = lane; i < 1024; i += stride)
        a[i] = fmax(pair_linear(second, b, 1024, 1024, i), 0.0f);
    barrier(CLK_LOCAL_MEM_FENCE);
    for (int i = lane; i < 1024; i += stride)
        b[i] = fmax(pair_linear(third, a, 1024, 1024, i), 0.0f);
    barrier(CLK_LOCAL_MEM_FENCE);

    for (int i = lane; i < 128; i += stride) {
        float2 r = pair_linear(head, b, 1024, 128, i);
        float2 y = i < 64 ? 1.0f / (1.0f + exp(-r)) : 0.5f * tanh(r);
        result[i] = y.x;
        result[128 + i] = y.y;
    }
}
