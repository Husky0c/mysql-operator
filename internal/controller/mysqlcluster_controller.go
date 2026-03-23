/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	mysqlv1 "cn.husky0c/mysql-operator/api/v1"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// MySQLClusterReconciler reconciles a MySQLCluster object
type MySQLClusterReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=mysql.cn.husky0c,resources=mysqlclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=mysql.cn.husky0c,resources=mysqlclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=mysql.cn.husky0c,resources=mysqlclusters/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// TODO(user): Modify the Reconcile function to compare the state specified by
// the MySQLCluster object against the actual cluster state, and then
// perform operations to make the cluster state reflect the state specified by
// the user.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.1/pkg/reconcile
func (r *MySQLClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := logf.FromContext(ctx)
	logger.Info("Start Reconcile MysqlCluster", "namespace", req.Namespace, "name", req.Name)

	var mysqlCluster mysqlv1.MySQLCluster
	if err := r.Get(ctx, req.NamespacedName, &mysqlCluster); err != nil {
		// client.IgnoreNotFound ：如果资源是被删除了才触发的 reconcile，
		// 直接忽略这个错误，不再重试，因为 K8s 的垃圾回收(GC)通常会清理子资源。
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	logger.Info("成功获取到 MySQLCluster 对象", "replicas", mysqlCluster.Spec.Replicas)

	// 1. 定义期望的StatefulSet名称，通常和CR同名
	stsName := mysqlCluster.Name
	namespace := mysqlCluster.Namespace

	// 2. 尝试从集群中获取StatefulSet
	var sts appsv1.StatefulSet //StatefulSet是k8s官方在appsv1定义的，区别于项目自定义的mysqlv1
	err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: stsName}, &sts)

	if err != nil && apierrors.IsNotFound(err) {
		// 3. 没有找到对应的StatefulSet资源， 说明还没创建，需要创建该资源
		logger.Info("没有找到对应的StatefulSet 资源, 需要创建", "StatefulSet.Namespace", namespace, "StatefulSet.Name", stsName)
		// 创建StatefulSet 资源
		newSts, buildErr := r.buildStatefulSet(&mysqlCluster)
		if buildErr != nil {
			logger.Error(buildErr, "构建StatefulSet 对象失败")
			return ctrl.Result{}, buildErr
		}

		// 调用kube-apiserver 实际创建
		if createErr := r.Create(ctx, newSts); createErr != nil {
			logger.Error(createErr, "创建StatefulSet 失败")
			return ctrl.Result{}, createErr
		}

		// 创建成功，写入日志
		logger.Info("创建StatefulSet 成功！", "Name", newSts.Name)
		return ctrl.Result{}, nil
	} else if err != nil {
		// 获取StatefulSet时出现了其他未知情况（比如网络问题、权限问题）
		logger.Error(err, "获取StatefulSet 失败")
		return ctrl.Result{}, err
	}

	// 5. 此时StatefulSet 已存在
	// 后续需要根据实际状态与期望状态之间的差异执行Update
	logger.Info("StatefulSet 已存在，执行状态同步", "StatefulSet.Name", stsName)

	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *MySQLClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&mysqlv1.MySQLCluster{}).
		Owns(&appsv1.StatefulSet{}).
		Named("mysqlcluster").
		Complete(r)
}

// 构造StatefulSet 对象
func (r *MySQLClusterReconciler) buildStatefulSet(cluster *mysqlv1.MySQLCluster) (*appsv1.StatefulSet, error) {
	// 定义 Pod 上的 Label，这是用来将 StatefulSet 和对应的 Pod 关联起来的纽带
	labels := map[string]string{
		"app":     "mysql-cluster",
		"cr-name": cluster.Name,
	}

	// 1. 组装Pod 模板
	podTemplate := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels: labels,
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "mysql",
					// 注入crds中期望的Image
					Image: cluster.Spec.Image,
					Ports: []corev1.ContainerPort{
						{
							Name:          "mysql-port",
							ContainerPort: 3306,
							Protocol:      corev1.ProtocolTCP,
						},
					},
					Env: []corev1.EnvVar{
						{
							Name: "MYSQL_ROOT_PASSWORD",
							ValueFrom: &corev1.EnvVarSource{
								SecretKeyRef: cluster.Spec.RootPasswordSecret,
							},
						},
					},
				},
			},
		},
	}

	// 2. 组装最终的StatefulSet
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cluster.Name,
			Namespace: cluster.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas: &cluster.Spec.Replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: labels,
			},
			Template: podTemplate,
			// 写PVC模板（待完成）
		},
	}

	// 3. 绑定OwnerReference：设定归属权
	// 告诉 K8s，这个 StatefulSet 是被谁（哪个 MySQLCluster CR）创建的。
	// 这样，在用户使用 kubectl delete mysqlcluster xx 的时候，K8s 的GC就会自动把这个 StatefulSet 一起删掉
	if err := ctrl.SetControllerReference(cluster, sts, r.Scheme); err != nil {
		return nil, err
	}

	return sts, nil
}
